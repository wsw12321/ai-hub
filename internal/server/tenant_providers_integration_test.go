//go:build integration

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/store"
)

// fakeTenantCPA plays CPA with the Gateway plugin for the member routes:
// account listing and control, the ownership protocol and credential deletion.
type fakeTenantCPA struct {
	mu             sync.Mutex
	registerImport func(registration, account string) *httptest.ResponseRecorder
	ownership      string
	accounts       []string
	deleted        []string
	quotaQueries   []string
}

func (c *fakeTenantCPA) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	route := strings.TrimPrefix(r.URL.Path, pluginRoutePrefix)
	switch {
	case r.Method == http.MethodGet && route == "upstream-accounts/capabilities":
		_, _ = w.Write([]byte(`{"protocol":"upstream_account_access_v1","group_upstream_account_scope":"group_upstream_account_scope_v1","account_egress":"account_egress_v1"}`))
	case r.Method == http.MethodGet && route == "upstream-accounts":
		var accounts []map[string]string
		for _, id := range c.accounts {
			accounts = append(accounts, map[string]string{"id": id, "masked_email": "u***@example.com", "plan": "plus", "status": "available",
				"cliproxy_status": "active", "gateway_manual_status": "enabled", "gateway_quota_status": "available", "last_synced_at": "2026-11-24T00:00:00Z"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"accounts": accounts})
	case r.Method == http.MethodGet && route == "upstream-accounts/concurrency":
		var accounts []map[string]any
		for _, id := range c.accounts {
			accounts = append(accounts, map[string]any{"id": id, "active_requests": 0})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sampled_at": time.Now().UTC(), "accounts": accounts})
	case r.Method == http.MethodPost && route == "upstream-accounts/quota":
		c.quotaQueries = append(c.quotaQueries, r.URL.Query().Get("id"))
		_, _ = w.Write([]byte(`{"id":6,"result":{"rateLimits":{"limitId":"codex","limitName":null,"primary":{"usedPercent":40,"windowDurationMins":300,"resetsAt":1800000000},"secondary":{"usedPercent":25,"windowDurationMins":10080,"resetsAt":1800600000},"rateLimitReachedType":null},"rateLimitsByLimitId":{"codex":{"limitId":"codex","limitName":null,"primary":{"usedPercent":40,"windowDurationMins":300,"resetsAt":1800000000},"secondary":{"usedPercent":25,"windowDurationMins":10080,"resetsAt":1800600000},"rateLimitReachedType":null}},"rateLimitResetCredits":null}}`))
	case r.Method == http.MethodPut && route == "upstream-accounts/status":
		_ = json.NewEncoder(w).Encode(map[string]string{"id": r.URL.Query().Get("id"), "status": "unavailable", "cliproxy_status": "active",
			"gateway_manual_status": "manual_disabled", "gateway_quota_status": "available"})
	case r.Method == http.MethodGet && route == "gateway-management/codex/ownership":
		if c.ownership == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"protocol": c.ownership})
	case r.Method == http.MethodPost && route == "gateway-management/codex/credentials":
		var body struct {
			Registration string `json:"registration_id"`
			Account      string `json:"refresh_token"` // synthetic grant identifies its fixture account
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || c.registerImport == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response := c.registerImport(body.Registration, body.Account)
		if response.Code != http.StatusOK {
			var result struct{ Error struct{ Code string } }
			_ = json.Unmarshal(response.Body.Bytes(), &result)
			w.WriteHeader(response.Code)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": result.Error.Code})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "account_id": body.Account})
	case r.Method == http.MethodDelete && route == "gateway-management/codex/accounts":
		id := r.URL.Query().Get("id")
		c.deleted = append(c.deleted, id)
		c.accounts = slices.DeleteFunc(c.accounts, func(value string) bool { return value == id })
		_, _ = w.Write([]byte(`{"status":"deleted"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
	}
}

func TestTenantProvidersHTTPPostgresIntegration(t *testing.T) {
	f := newInvitationHTTPFixture(t)
	ctx := context.Background()
	alice, aliceSession, aliceCookie := profileHTTPMember(t, f, "tenant-alice")
	bob, _, bobCookie := profileHTTPMember(t, f, "tenant-bob")
	cpa := &fakeTenantCPA{ownership: "credential_ownership_v1"}
	sidecar := httptest.NewServer(http.HandlerFunc(cpa.serve))
	t.Cleanup(sidecar.Close)
	base, _ := url.Parse(sidecar.URL)
	f.s.config.SidecarURL = base
	f.s.config.CPAManagementToken = testManagementKey
	f.s.config.SidecarToken = "sidecar-secret"
	f.s.config.APIKeyEncryptionKey = []byte(strings.Repeat("e", 32))
	f.s.upstream = withManagement(gatewayproxy.New(base, "sidecar-secret"))
	f.s.anthropic, f.s.antigravity = nil, nil

	cpa.registerImport = func(registration, account string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/upstream-accounts/register-egress", strings.NewReader(
			`{"registration_id":"`+registration+`","provider":"codex","account_id":"`+account+`"}`))
		req.Header.Set("Authorization", "Bearer sidecar-secret")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, req)
		return w
	}

	// The platform-only configuration also reports the result, without a
	// separate egress service.
	platformGrant := map[string]any{"refresh_token": "c000000000000003"}
	for _, want := range []bool{false, true} {
		result := invitationResponse(t, f.send(t, "POST", "/admin/cpa/api/codex/credentials", platformGrant, f.cookie, 200))
		if result["already_present"] != want {
			t.Fatalf("platform registration result %v", result)
		}
	}

	// The switch is off: the member routes do not exist, and the Owner never
	// uses them.
	f.send(t, "GET", "/admin/me/providers", nil, aliceCookie, 404)
	f.send(t, "GET", "/admin/me/providers/codex/accounts", nil, aliceCookie, 404)
	f.send(t, "GET", "/admin/me/egress-servers", nil, aliceCookie, 404)
	f.send(t, "GET", "/admin/me/providers", nil, f.cookie, 403)
	if state := invitationResponse(t, f.send(t, "GET", "/admin/state", nil, aliceCookie, 200)); state["marketplace"].(map[string]any)["enabled"] != false {
		t.Fatalf("state %v", state["marketplace"])
	}

	// Turning it on needs account egress.
	settings := invitationResponse(t, f.send(t, "GET", "/admin/market/settings", nil, f.cookie, 200))
	enable := map[string]any{"enabled": true, "commission_rate": "0", "max_accounts_per_user": 2, "max_plans_per_user": 1,
		"allow_member_suppliers": false, "max_egress_servers_per_user": 1, "revision": settings["revision"]}
	f.send(t, "PUT", "/admin/market/settings", enable, f.cookie, 409)
	f.s.config.EgressControlKey = strings.Repeat("k", 32)
	invitationResponse(t, f.send(t, "PUT", "/admin/market/settings", enable, f.cookie, 200))
	state := invitationResponse(t, f.send(t, "GET", "/admin/state", nil, aliceCookie, 200))["marketplace"].(map[string]any)
	if state["enabled"] != true || state["max_accounts_per_user"] != float64(2) || state["max_egress_servers_per_user"] != float64(1) ||
		!slices.Equal(state["providers"].([]any), []any{"codex"}) {
		t.Fatalf("member marketplace state %v", state)
	}
	f.send(t, "GET", "/admin/me/providers", nil, f.cookie, 403)
	// The Owner's accounts are the platform's: the member page's routes refuse
	// the Owner too.
	f.send(t, "GET", "/admin/me/providers/codex/accounts", nil, f.cookie, 403)
	f.send(t, "PUT", "/admin/me/providers/codex/accounts/c000000000000003/quota-guard", map[string]any{"limited": true}, f.cookie, 403)
	f.send(t, "POST", "/admin/me/providers/codex/accounts/c000000000000003/rate-limits", map[string]any{"method": "account/rateLimits/read", "id": 6}, f.cookie, 403)
	// A provider the deployment does not run has no member page.
	f.send(t, "GET", "/admin/me/providers/anthropic/accounts", nil, aliceCookie, 404)

	// Accounts arrive through logins, as the plugin's registration commits them.
	login := func(owner, account string) {
		t.Helper()
		scope := f.s.store.WithUpstreamOwner(owner)
		actor := f.owner.ID
		if owner != "" {
			actor = owner
		}
		registration, err := scope.CreateEgressRegistration(ctx, "codex", nil, store.EgressActor{UserID: actor})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.store.PrepareEgressRegistration(ctx, registration.ID, "codex", account); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.store.CommitEgressRegistration(ctx, registration.ID, "codex", account); err != nil {
			t.Fatal(err)
		}
	}
	const aliceAccount, bobAccount, platformAccount = "a000000000000001", "b000000000000002", "c000000000000003"
	login(alice.ID, aliceAccount)
	login(bob.ID, bobAccount)
	login("", platformAccount)
	cpa.accounts = []string{aliceAccount, bobAccount, platformAccount}

	listed := func(cookie string) []string {
		t.Helper()
		response := invitationResponse(t, f.send(t, "GET", "/admin/me/providers", nil, cookie, 200))
		var ids []string
		for _, item := range response["accounts"].([]any) {
			account := item.(map[string]any)
			if account["can_manage"] != true || account["provider"] != "codex" {
				t.Fatalf("account %v", account)
			}
			ids = append(ids, account["id"].(string))
		}
		return ids
	}
	if ids := listed(aliceCookie); !slices.Equal(ids, []string{aliceAccount}) {
		t.Fatalf("alice sees %v", ids)
	}
	// The member's "上游账号" page lists the same accounts in the Owner's
	// shape, without the platform's data.
	page := func(cookie string) map[string]any {
		t.Helper()
		response := invitationResponse(t, f.send(t, "GET", "/admin/me/providers/codex/accounts", nil, cookie, 200))
		if _, ok := response["unattributed"]; ok {
			t.Fatalf("member page carries unattributed usage: %v", response)
		}
		if meta := response["tenant"].(map[string]any); meta["max_accounts_per_user"] != float64(2) || meta["member_suppliers"] != false {
			t.Fatalf("tenant meta %v", meta)
		}
		return response
	}
	pageAccounts := func(cookie string) map[string]map[string]any {
		t.Helper()
		result := map[string]map[string]any{}
		for _, item := range page(cookie)["accounts"].([]any) {
			account := item.(map[string]any)
			if _, ok := account["access_mode"]; ok {
				t.Fatalf("member account carries access mode: %v", account)
			}
			result[account["id"].(string)] = account
		}
		return result
	}
	if accounts := pageAccounts(aliceCookie); len(accounts) != 1 || accounts[aliceAccount]["can_manage"] != true ||
		accounts[aliceAccount]["admin_suspended"] != false || accounts[aliceAccount]["target_share"] == nil {
		t.Fatalf("alice page %v", accounts)
	}
	if count := page(aliceCookie)["tenant"].(map[string]any)["account_count"]; count != float64(1) {
		t.Fatalf("alice account count %v", count)
	}

	// A member manages only their own accounts; anything else does not exist.
	member := "/admin/me/providers/codex/accounts/"
	f.send(t, "PUT", member+aliceAccount+"/alias", map[string]any{"alias": "mine"}, aliceCookie, 200)
	f.send(t, "PUT", member+aliceAccount+"/allocation-weight", map[string]any{"weight": 3}, aliceCookie, 200)
	if account := pageAccounts(aliceCookie)[aliceAccount]; account["allocation_weight"] != float64(3) || account["alias"] != "mine" {
		t.Fatalf("alice account after writes %v", account)
	}
	for _, id := range []string{bobAccount, platformAccount} {
		f.send(t, "PUT", member+id+"/quota-guard", map[string]any{"limited": true}, aliceCookie, 404)
		f.send(t, "POST", member+id+"/rate-limits", map[string]any{"method": "account/rateLimits/read", "id": 6}, aliceCookie, 404)
		f.send(t, "PUT", member+id+"/alias", map[string]any{"alias": "theirs"}, aliceCookie, 404)
		f.send(t, "PUT", member+id+"/concurrent-limit", map[string]any{"concurrent_limit": 2}, aliceCookie, 404)
		f.send(t, "PUT", member+id+"/status", map[string]any{"enabled": false}, aliceCookie, 404)
		f.send(t, "POST", member+id+"/refresh", map[string]any{}, aliceCookie, 404)
		f.send(t, "DELETE", member+id, map[string]any{}, aliceCookie, 404)
	}
	// Account settings need only the session; changing egress, removing an
	// account or adding a credential still needs a recent verification.
	if _, err := f.s.store.DB().ExecContext(ctx, `UPDATE sessions SET recently_verified_at=now()-interval '6 minutes' WHERE id=$1`, aliceSession.ID); err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", member+aliceAccount+"/alias", map[string]any{"alias": "mine"}, aliceCookie, 200)
	// The quota guard and the official rate limits are account checks too.
	if guard := invitationResponse(t, f.send(t, "PUT", member+aliceAccount+"/quota-guard", map[string]any{"limited": true}, aliceCookie, 200))["quota_guard"].(map[string]any); guard["status"] != "limited" {
		t.Fatalf("guard %v", guard)
	}
	if guard := pageAccounts(aliceCookie)[aliceAccount]["quota_guard"].(map[string]any); guard["status"] != "limited" {
		t.Fatalf("listed guard %v", guard)
	}
	f.send(t, "PUT", member+aliceAccount+"/quota-guard", map[string]any{"limited": false}, aliceCookie, 200)
	limits := invitationResponse(t, f.send(t, "POST", member+aliceAccount+"/rate-limits", map[string]any{"method": "account/rateLimits/read", "id": 6}, aliceCookie, 200))
	if limits["id"] != float64(6) || limits["result"] == nil || !slices.Equal(cpa.quotaQueries, []string{aliceAccount}) {
		t.Fatalf("rate limits %v, queries %v", limits, cpa.quotaQueries)
	}
	f.send(t, "PUT", member+aliceAccount+"/egress", map[string]any{"egress_server_id": nil}, aliceCookie, 403)
	f.send(t, "DELETE", member+aliceAccount, map[string]any{}, aliceCookie, 403)
	f.send(t, "POST", "/admin/me/providers/codex/credentials", map[string]any{}, aliceCookie, 403)
	if err := f.s.store.MarkSessionVerified(ctx, aliceSession.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// The Owner's routes manage platform accounts only.
	f.send(t, "PUT", "/admin/upstream-accounts/"+aliceAccount+"/alias", map[string]any{"alias": "owner"}, f.cookie, 404)
	f.send(t, "PUT", "/admin/upstream-accounts/"+aliceAccount+"/status", map[string]any{"enabled": false}, f.cookie, 404)
	f.send(t, "PUT", "/admin/upstream-accounts/"+platformAccount+"/alias", map[string]any{"alias": "platform"}, f.cookie, 200)

	// The Owner sees tenant accounts on their own page, and moderates them.
	tenantPage := invitationResponse(t, f.send(t, "GET", "/admin/tenant-providers", nil, f.cookie, 200))
	if accounts := tenantPage["accounts"].([]any); len(accounts) != 2 {
		t.Fatalf("tenant accounts %v", accounts)
	}
	f.send(t, "GET", "/admin/tenant-providers", nil, aliceCookie, 403)
	f.send(t, "PUT", "/admin/tenant-providers/"+aliceAccount+"/suspension", map[string]any{"suspended": true}, aliceCookie, 403)
	suspended := invitationResponse(t, f.send(t, "PUT", "/admin/tenant-providers/"+aliceAccount+"/suspension", map[string]any{"suspended": true}, f.cookie, 200))
	if suspended["admin_suspended"] != true || suspended["owner_username"] != alice.Username {
		t.Fatalf("suspended %v", suspended)
	}
	f.send(t, "PUT", "/admin/tenant-providers/"+platformAccount+"/suspension", map[string]any{"suspended": true}, f.cookie, 404)
	f.send(t, "PUT", member+aliceAccount+"/status", map[string]any{"enabled": true}, aliceCookie, 409)
	if account := pageAccounts(aliceCookie)[aliceAccount]; account["admin_suspended"] != true || account["status"] != "unavailable" || account["target_share"] != "0" {
		t.Fatalf("suspended account on alice's page %v", account)
	}
	f.send(t, "PUT", "/admin/tenant-providers/"+aliceAccount+"/suspension", map[string]any{"suspended": false}, f.cookie, 200)

	// Only the Owner transfers.
	transfer := map[string]any{"owner_user_id": alice.ID, "expected_owner_user_id": bob.ID}
	f.send(t, "PUT", "/admin/upstream-accounts/"+bobAccount+"/owner", transfer, aliceCookie, 403)
	f.send(t, "PUT", "/admin/upstream-accounts/"+bobAccount+"/owner", map[string]any{"owner_user_id": alice.ID, "expected_owner_user_id": alice.ID}, f.cookie, 409)
	f.send(t, "PUT", "/admin/upstream-accounts/"+bobAccount+"/owner", transfer, f.cookie, 200)
	if ids := listed(aliceCookie); !slices.Equal(ids, []string{aliceAccount, bobAccount}) && !slices.Equal(ids, []string{bobAccount, aliceAccount}) {
		t.Fatalf("alice after transfer sees %v", ids)
	}
	if ids := listed(bobCookie); len(ids) != 0 {
		t.Fatalf("bob after transfer sees %v", ids)
	}

	// Member egress nodes: public IPv4 only, within the limit, private to
	// their owner.
	node := func(server string) map[string]any {
		return map[string]any{"name": "home " + server, "protocol": "ss", "server": server, "port": 8388, "cipher": "aes-256-gcm",
			"username": "", "password": "secret-password", "udp": false}
	}
	f.send(t, "POST", "/admin/me/egress-servers", node("proxy.example.com"), aliceCookie, 400)
	f.send(t, "POST", "/admin/me/egress-servers", node("192.168.1.10"), aliceCookie, 400)
	created := invitationResponse(t, f.send(t, "POST", "/admin/me/egress-servers", node("8.8.8.8"), aliceCookie, 201))["server"].(map[string]any)
	nodeID := created["id"].(string)
	f.send(t, "POST", "/admin/me/egress-servers", node("8.8.4.4"), aliceCookie, 409)
	// Only the Owner reads or changes the domain allowlist; a member's listing
	// never carries it, and a refused name does not reveal the list.
	f.send(t, "GET", "/admin/egress-allowed-domains", nil, aliceCookie, 403)
	f.send(t, "PUT", "/admin/egress-allowed-domains", map[string]any{"domains": []string{"proxy.example.com"}}, aliceCookie, 403)
	if listing := invitationResponse(t, f.send(t, "GET", "/admin/me/egress-servers", nil, aliceCookie, 200)); listing["allowed_domains"] != nil || listing["max_allowed_domains"] != nil {
		t.Fatalf("member listing exposes the allowlist: %v", listing)
	}
	if _, ok := invitationResponse(t, f.send(t, "GET", "/admin/egress-allowed-domains", nil, f.cookie, 200))["domains"].([]any); !ok {
		t.Fatal("owner allowlist response has no domain list")
	}
	if _, ok := invitationResponse(t, f.send(t, "GET", "/admin/egress-servers", nil, f.cookie, 200))["allowed_domains"].([]any); !ok {
		t.Fatal("owner egress listing has no allowlist")
	}
	f.send(t, "PUT", "/admin/egress-allowed-domains", map[string]any{"domains": []string{"localhost"}}, f.cookie, 400)
	if refused := f.send(t, "POST", "/admin/me/egress-servers", node("refused.example.com"), aliceCookie, 400); !strings.Contains(refused.Body.String(), "egress_domain_not_allowed") || strings.Contains(refused.Body.String(), "example.com") {
		t.Fatalf("refused name body %s", refused.Body.String())
	}
	if servers := invitationResponse(t, f.send(t, "GET", "/admin/me/egress-servers", nil, bobCookie, 200))["servers"].([]any); len(servers) != 0 {
		t.Fatalf("bob sees nodes %v", servers)
	}
	f.send(t, "PUT", "/admin/me/egress-servers/"+nodeID, node("1.1.1.1"), bobCookie, 404)
	f.send(t, "DELETE", "/admin/me/egress-servers/"+nodeID, map[string]any{}, bobCookie, 404)
	for _, server := range invitationResponse(t, f.send(t, "GET", "/admin/egress-servers", nil, f.cookie, 200))["servers"].([]any) {
		if server.(map[string]any)["id"] == nodeID {
			t.Fatal("the Owner's node list shows a member's node")
		}
	}
	f.send(t, "PUT", member+aliceAccount+"/egress", map[string]any{"egress_server_id": nodeID}, aliceCookie, 200)
	// The Owner removes a member's node only once no account is bound to it;
	// members never reach the Owner's route.
	f.send(t, "DELETE", "/admin/tenant-providers/egress-servers/"+nodeID, map[string]any{}, f.cookie, 409)
	f.send(t, "DELETE", "/admin/tenant-providers/egress-servers/"+nodeID, map[string]any{}, aliceCookie, 403)
	f.send(t, "PUT", "/admin/upstream-accounts/"+platformAccount+"/egress", map[string]any{"egress_server_id": nodeID}, f.cookie, 404)

	// Credentials are identified before enforcing the limit. A member with
	// two accounts can reauthorize either, but cannot add a third.
	importPath := "/admin/me/providers/codex/credentials"
	newSeat := map[string]any{"refresh_token": "d000000000000004"}
	if result := invitationResponse(t, f.send(t, "POST", importPath, newSeat, bobCookie, 200)); result["already_present"] != false {
		t.Fatal(result)
	}
	if result := invitationResponse(t, f.send(t, "POST", importPath, map[string]any{"refresh_token": bobAccount}, aliceCookie, 200)); result["already_present"] != true {
		t.Fatal(result)
	}
	importBody := map[string]any{"refresh_token": "f000000000000006"}
	f.send(t, "POST", "/admin/me/providers/codex/credentials", importBody, aliceCookie, 409)
	cpa.mu.Lock()
	cpa.ownership = ""
	cpa.mu.Unlock()
	f.send(t, "POST", "/admin/me/providers/codex/credentials", importBody, aliceCookie, 503)

	// The plugin learns why a registration was refused.
	registration, err := f.s.store.WithUpstreamOwner(bob.ID).CreateEgressRegistration(ctx, "codex", nil, store.EgressActor{UserID: bob.ID})
	if err != nil {
		t.Fatal(err)
	}
	refusal := httptest.NewRequest(http.MethodPost, "/internal/upstream-accounts/register-egress",
		strings.NewReader(`{"registration_id":"`+registration.ID+`","provider":"codex","account_id":"`+platformAccount+`"}`))
	refusal.Header.Set("Authorization", "Bearer sidecar-secret")
	refusal.Header.Set("Content-Type", "application/json")
	refused := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(refused, refusal)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"account_owned_elsewhere"`) {
		t.Fatalf("refused registration: %d %s", refused.Code, refused.Body.String())
	}

	// Deleting drains the account in CPA, removes the credential and releases
	// the account.
	f.send(t, "DELETE", member+aliceAccount, map[string]any{}, aliceCookie, 200)
	if !slices.Contains(cpa.deleted, aliceAccount) {
		t.Fatalf("credential not deleted in CPA: %v", cpa.deleted)
	}
	ownership, err := f.s.store.UpstreamAccountOwnership(ctx, aliceAccount)
	if err != nil || !ownership.CredentialRemoved {
		t.Fatalf("released ownership=%+v err=%v", ownership, err)
	}
	if ids := listed(aliceCookie); !slices.Equal(ids, []string{bobAccount}) {
		t.Fatalf("alice after deletion sees %v", ids)
	}
	if count := invitationResponse(t, f.send(t, "GET", "/admin/me/providers", nil, aliceCookie, 200))["account_count"]; count != float64(1) {
		t.Fatalf("account count %v", count)
	}
	// Releasing the account unbound the node: the Owner can now delete it,
	// for example before deleting a disabled member.
	tenantNodes := invitationResponse(t, f.send(t, "GET", "/admin/tenant-providers", nil, f.cookie, 200))["egress_servers"].([]any)
	if len(tenantNodes) != 1 || tenantNodes[0].(map[string]any)["owner_status"] != "active" || tenantNodes[0].(map[string]any)["bound_accounts"] != float64(0) {
		t.Fatalf("tenant nodes before deletion = %v", tenantNodes)
	}
	f.send(t, "DELETE", "/admin/tenant-providers/egress-servers/"+nodeID, map[string]any{}, f.cookie, 200)
	f.send(t, "DELETE", "/admin/tenant-providers/egress-servers/"+nodeID, map[string]any{}, f.cookie, 404)
	if servers := invitationResponse(t, f.send(t, "GET", "/admin/me/egress-servers", nil, aliceCookie, 200))["servers"].([]any); len(servers) != 0 {
		t.Fatalf("alice still has nodes %v", servers)
	}
	var deletedBy string
	if err := f.s.store.DB().QueryRowContext(ctx, `SELECT actor_user_id::text FROM audit_events WHERE event_type='egress_server.deleted' AND subject_id=$1`, nodeID).Scan(&deletedBy); err != nil || deletedBy != f.owner.ID {
		t.Fatalf("node deletion audit actor = %q, %v", deletedBy, err)
	}

	// Switching the marketplace off closes the member routes again.
	current := invitationResponse(t, f.send(t, "GET", "/admin/market/settings", nil, f.cookie, 200))
	enable["enabled"], enable["revision"] = false, current["revision"]
	f.send(t, "PUT", "/admin/market/settings", enable, f.cookie, 200)
	f.send(t, "GET", "/admin/me/providers", nil, aliceCookie, 404)
	f.send(t, "GET", "/admin/me/providers/codex/accounts", nil, aliceCookie, 404)
	f.send(t, "PUT", member+bobAccount+"/alias", map[string]any{"alias": "x"}, aliceCookie, 404)
	f.send(t, "PUT", member+bobAccount+"/quota-guard", map[string]any{"limited": false}, aliceCookie, 404)
	if state := invitationResponse(t, f.send(t, "GET", "/admin/state", nil, aliceCookie, 200))["marketplace"].(map[string]any); state["providers"] != nil {
		t.Fatalf("providers listed while the marketplace is off: %v", state)
	}
}
