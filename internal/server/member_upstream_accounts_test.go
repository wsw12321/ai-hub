package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/store"
)

const memberUpstreamTenant = "11111111-2222-4333-8444-555555555555"

// TestTenantUpstreamAccountsOmitPlatformData covers the member's "上游账号"
// list: the Owner's handler, scoped to the member, answers in the Owner's
// shape without the platform's access lists or unattributed usage, computes
// allocation among the member's own accounts and adds the member's
// suspension and account limit.
func TestTenantUpstreamAccountsOmitPlatformData(t *testing.T) {
	var allocationArgs []driver.NamedValue
	var allocationQuery string
	db := sql.OpenDB(statusTestConnector{conn: &statusTestConn{query: func(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "a.access_mode"):
			t.Fatal("a member's list read the platform's access lists")
		case strings.Contains(query, "WITH account_costs AS"):
			allocationQuery, allocationArgs = query, args
		case strings.Contains(query, "count(*) FROM upstream_accounts WHERE owner_user_id"):
			if len(args) != 1 || args[0].Value != memberUpstreamTenant {
				t.Fatalf("count args=%v", args)
			}
			return &upstreamAuditRows{columns: []string{"count"}, values: []driver.Value{int64(1)}}, nil
		case strings.Contains(query, "admin_suspended") && strings.Contains(query, "FROM upstream_accounts WHERE provider"):
			now := time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC)
			return &upstreamAuditRows{
				columns: []string{"id", "display_name", "masked_email", "plan", "status", "last_synced_at", "created_at", "updated_at",
					"allocation_weight", "concurrent_limit", "alias", "admin_suspended"},
				values: []driver.Value{"0123456789abcdef", "", "u***@example.com", "plus", "available", now, now, now, int64(20), int64(1), "主力 Plus", true},
			}, nil
		case strings.Contains(query, "WITH usage_source AS"):
			if !slices.ContainsFunc(args, func(arg driver.NamedValue) bool { return arg.Value == memberUpstreamTenant }) {
				t.Fatalf("summary is not scoped to the member: %v", args)
			}
		}
		return (upstreamSummaryConn{}).QueryContext(ctx, query, args)
	}}})
	t.Cleanup(func() { _ = db.Close() })
	baseURL, _ := url.Parse("http://sidecar.internal")
	server := &Server{store: store.New(db), upstream: withManagement(gatewayproxy.NewWithHTTPClient(baseURL, "test", &http.Client{Transport: quotaRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("sidecar offline")
	})}))}

	request := httptest.NewRequest(http.MethodGet, "/admin/me/providers/codex/accounts", nil)
	ctx := context.WithValue(request.Context(), marketplaceContextKey{}, store.MarketplaceSettings{Enabled: true, MaxAccountsPerUser: 7})
	request = withAccountScope(request.WithContext(ctx), accountScope{provider: store.UpstreamProviderCodex, tenant: memberUpstreamTenant})
	w := httptest.NewRecorder()
	server.upstreamAccountsJSON(w, request)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(allocationArgs) != 4 || allocationArgs[3].Value != memberUpstreamTenant ||
		!strings.Contains(allocationQuery, "owner_user_id IS NOT DISTINCT FROM") || !strings.Contains(allocationQuery, "NOT a.admin_suspended") {
		t.Fatalf("allocation is not scoped to the member: args=%v", allocationArgs)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["unattributed"]; ok {
		t.Fatalf("member list carries unattributed usage: %s", w.Body.String())
	}
	if raw["quota_guard_safety_percent"] != float64(5) {
		t.Fatalf("safety percent missing: %s", w.Body.String())
	}
	tenant, _ := raw["tenant"].(map[string]any)
	if tenant["account_count"] != float64(1) || tenant["max_accounts_per_user"] != float64(7) || tenant["member_suppliers"] != false {
		t.Fatalf("tenant meta=%v", raw["tenant"])
	}
	accounts, _ := raw["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("accounts=%v", raw["accounts"])
	}
	account := accounts[0].(map[string]any)
	for _, key := range []string{"access_mode", "authorized_user_ids"} {
		if _, ok := account[key]; ok {
			t.Fatalf("member account carries platform field %s: %v", key, account)
		}
	}
	if account["admin_suspended"] != true || account["status"] != "unavailable" || account["allocation_weight"] != float64(20) ||
		account["target_share"] != "1" || account["quota_guard"] == nil {
		t.Fatalf("member account=%v", account)
	}

	// The Owner's list keeps its shape.
	w = httptest.NewRecorder()
	allowAccess := sql.OpenDB(upstreamSummaryConnector{})
	t.Cleanup(func() { _ = allowAccess.Close() })
	server.store = store.New(allowAccess)
	server.upstreamAccountsJSON(w, httptest.NewRequest(http.MethodGet, "/admin/upstream-accounts", nil))
	raw = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &raw) != nil {
		t.Fatalf("owner status=%d body=%s", w.Code, w.Body.String())
	}
	if _, ok := raw["tenant"]; ok {
		t.Fatalf("owner list carries tenant meta: %s", w.Body.String())
	}
	owned := raw["accounts"].([]any)[0].(map[string]any)
	if owned["access_mode"] != "shared" || owned["authorized_user_ids"] == nil {
		t.Fatalf("owner account lost access fields: %v", owned)
	}
	if _, ok := owned["admin_suspended"]; ok {
		t.Fatalf("owner account gained admin_suspended: %v", owned)
	}
}

// TestTenantProviderCapabilityRoutes refuses member routes for providers
// without the capability, before any handler runs.
func TestTenantProviderCapabilityRoutes(t *testing.T) {
	called := false
	handler := tenantProviderIn([]string{store.UpstreamProviderCodex}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	mux := http.NewServeMux()
	mux.Handle("POST /admin/me/providers/{provider}/accounts/{id}/rate-limits", handler)
	for provider, want := range map[string]int{"codex": http.StatusOK, "anthropic": http.StatusNotFound, "antigravity": http.StatusNotFound} {
		called = false
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/me/providers/"+provider+"/accounts/0123456789abcdef/rate-limits", nil))
		if w.Code != want || called != (want == http.StatusOK) {
			t.Fatalf("%s: status=%d called=%v", provider, w.Code, called)
		}
		if want == http.StatusNotFound && !strings.Contains(w.Body.String(), "provider_not_found") {
			t.Fatalf("%s: body=%s", provider, w.Body.String())
		}
	}
}

// TestTenantProviderNamesFollowConfiguredClients lists only the providers the
// deployment runs; members see tabs and routes for those alone.
func TestTenantProviderNamesFollowConfiguredClients(t *testing.T) {
	baseURL, _ := url.Parse("http://sidecar.internal")
	client := gatewayproxy.New(baseURL, "test")
	for _, test := range []struct {
		server *Server
		want   []string
	}{
		{&Server{}, []string{}},
		{&Server{upstream: client}, []string{"codex"}},
		{&Server{upstream: client, anthropic: client}, []string{"codex", "anthropic"}},
		{&Server{upstream: client, anthropic: client, antigravity: client}, []string{"codex", "anthropic", "antigravity"}},
		{&Server{antigravity: client}, []string{"antigravity"}},
	} {
		if got := test.server.tenantProviderNames(); !slices.Equal(got, test.want) {
			t.Fatalf("providers=%v, want %v", got, test.want)
		}
	}
}
