//go:build integration

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/wsw/codex-gateway/internal/config"
	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/security"
	"github.com/wsw/codex-gateway/internal/store"
)

// Exercise both passes through the real mux, key verification, funding layers
// and settlement. Only the final official provider is a fixture.
func TestLocalSupplierGatewayIntegration(t *testing.T) {
	f := newInvitationHTTPFixture(t)
	s, ctx := f.s, t.Context()
	member, _, cookie := profileHTTPMember(t, f, "local-supplier")
	const model, localID, officialID = "gpt-6.1-sol", "1111111111111111", "2222222222222222"
	pepper := []byte(strings.Repeat("k", 32))
	s.config.KeyPepper, s.config.APIKeyEncryptionKey = pepper, pepper
	s.config.BodyLimit = 1 << 20
	s.config.SuppliersEnabled = true
	s.config.EgressControlKey = strings.Repeat("e", 32)
	s.config.Limits = config.Limits{KeyRPM: 100, UserRPM: 100, KeyConcurrent: 8, UserConcurrent: 8, GlobalConcurrent: 16, KeyRequestsPerDay: 100}
	var err error
	s.config.UsagePricing, err = config.DefaultUsagePricing()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.SyncModelAccessCatalog(ctx, s.config.UsagePricing.ManageableModelNames()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB().ExecContext(ctx, "UPDATE marketplace_settings SET enabled=true, allow_member_suppliers=true"); err != nil {
		t.Fatal(err)
	}
	makeKey := func(userID, name string) (string, string) {
		t.Helper()
		device, err := s.store.CreateDevice(ctx, store.CreateDeviceParams{UserID: userID, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		key, err := security.GenerateAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		hash, err := security.HashAPIKey(pepper, key.Token)
		if err != nil {
			t.Fatal(err)
		}
		cipher, err := security.EncryptAPIKeySecret(pepper, userID, key.PublicID, key.Token)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := s.store.CreateAPIKey(ctx, store.CreateAPIKeyParams{UserID: userID, DeviceID: device.ID, Name: name,
			PublicID: key.PublicID, KeyPrefix: key.Prefix, KeyHash: hash[:], SecretCiphertext: cipher, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return key.Token, saved.ID
	}
	caller, callerID := makeKey(member.ID, "caller")
	supplierKey, keyID := makeKey(member.ID, "supplier")
	cipher, err := security.EncryptSupplierKey(pepper, localID, supplierKey)
	if err != nil {
		t.Fatal(err)
	}
	err = s.store.WithUpstreamOwner(member.ID).CreateModelSupplier(ctx, store.ModelSupplier{ID: localID, Provider: "codex",
		BaseURL: s.config.PublicURL.String() + "/v1", Models: []string{model}, Ciphertext: cipher}, "", store.EgressActor{UserID: member.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Leave spare slots so only the per-request chain excludes the supplier.
	if _, err := s.store.DB().ExecContext(ctx, `UPDATE upstream_accounts SET concurrent_limit=8 WHERE id=$1`, localID); err != nil {
		t.Fatal(err)
	}
	// Marketplace mode only routes previously registered official accounts.
	if _, err := s.store.DB().ExecContext(ctx, `INSERT INTO upstream_accounts(id,provider,status,credential_kind) VALUES($1,'codex','available','oauth')`, officialID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.AdjustUserBalance(ctx, store.AdjustUserBalanceParams{BillingWriteParams: store.BillingWriteParams{
		OperationID: uuid.NewString(), ActorUserID: f.owner.ID, Reason: "test credit"}, UserID: member.ID, USDAmount: "10"}); err != nil {
		t.Fatal(err)
	}

	var calls, heldDuringStream atomic.Int32
	var noOfficial atomic.Bool
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pluginPath("upstream-accounts"):
			if noOfficial.Load() {
				writeJSON(w, 200, map[string]any{"accounts": []gatewayproxy.UpstreamAccount{}})
				return
			}
			writeJSON(w, 200, map[string]any{"accounts": []gatewayproxy.UpstreamAccount{{ID: officialID, DisplayName: "official", MaskedEmail: "o***@example.com", Plan: "unknown", Status: "available", CliproxyStatus: "active", GatewayManualStatus: "enabled", GatewayQuotaStatus: "available", LastSyncedAt: time.Now().UTC()}}})
		case pluginPath("upstream-accounts/capabilities"):
			writeJSON(w, 200, map[string]string{"protocol": gatewayproxy.AccountAccessProtocolV1, "group_upstream_account_scope": gatewayproxy.GroupUpstreamAccountScopeV1})
		case pluginPath("upstream-accounts/funding-layers"):
			writeJSON(w, 200, map[string]string{"protocol": gatewayproxy.GroupUpstreamAccountLayersV1})
		case "/v1/models":
			writeJSON(w, 200, map[string]any{"object": "list", "data": []map[string]string{{"id": model, "object": "model"}}})
		case "/v1/responses":
			calls.Add(1)
			reportAllocation(t, s, "codex", r, officialID)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":%q,\"status\":\"in_progress\"}}\n\n", model)
			w.(http.Flusher).Flush()
			// Every hop has sent its body and started its response. None may
			// keep a request spool permit for the rest of the stream.
			deadline := time.Now().Add(5 * time.Second)
			for len(s.spoolSlots) != 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if held := len(s.spoolSlots); held != 0 {
				heldDuringStream.Store(int32(held))
			}
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":%q,\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"total_tokens\":110}}}\n\n", model)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cpa.Close()
	u, _ := url.Parse(cpa.URL)
	s.upstream = withManagement(gatewayproxy.New(u, "fixture"))
	useLedger(s, s.upstream)
	s.anthropic, s.antigravity = nil, nil
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"`+model+`","input":"hello","prompt_cache_key":"same-chat"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+caller)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if held := heldDuringStream.Swap(0); held != 0 {
			t.Fatalf("%d request spool permits held while the response streamed", held)
		}
		if held := len(s.spoolSlots); held != 0 {
			t.Fatalf("%d request spool permits held after the request", held)
		}
		return w
	}
	for i := int32(1); i <= 2; i++ {
		w := send()
		if w.Code != 200 || calls.Load() != i {
			var details string
			_ = s.store.DB().QueryRowContext(ctx, `SELECT coalesce(string_agg(coalesce(error_code,'') || '/' || state, ', '),'') FROM usage_requests`).Scan(&details)
			t.Log(details)
			t.Fatalf("request %d: %d %s, calls %d", i, w.Code, w.Body, calls.Load())
		}
		var outer, inner, settled int32
		err := s.store.DB().QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE u.api_key_id=$1 AND u.upstream_account_id=$2 AND b.charged_usd=0),
			count(*) FILTER(WHERE u.api_key_id=$3 AND u.upstream_account_id=$4 AND b.charged_usd>0), count(DISTINCT u.request_id)
			FROM usage_requests u JOIN billing_reservations b USING(request_id) WHERE b.state='settled' AND u.state='completed'`,
			callerID, localID, keyID, officialID).Scan(&outer, &inner, &settled)
		if err != nil || outer != i || inner != i || settled != 2*i {
			t.Fatalf("settled outer=%d inner=%d total=%d: %v", outer, inner, settled, err)
		}
	}
	// Key replacement uses the real catalog and normal authentication even
	// though this test has no usable account-egress transport.
	route := "/admin/me/providers/codex/suppliers/" + localID
	f.send(t, "PUT", route, map[string]any{"api_key": "invalid"}, cookie, http.StatusBadGateway)
	f.send(t, "PUT", route, map[string]any{"api_key": supplierKey}, cookie, http.StatusOK)
	// A now calls the second member's B. B calls back as the first member:
	// A remains excluded even though it was two hops ago and has spare slots.
	other, _, _ := profileHTTPMember(t, f, "other-supplier")
	otherToken, otherKeyID := makeKey(other.ID, "other")
	backToken, backKeyID := makeKey(member.ID, "return")
	const secondID = "3333333333333333"
	backCipher, err := security.EncryptSupplierKey(pepper, secondID, backToken)
	if err != nil {
		t.Fatal(err)
	}
	err = s.store.WithUpstreamOwner(other.ID).CreateModelSupplier(ctx, store.ModelSupplier{ID: secondID,
		Provider: "codex", BaseURL: s.localSupplierBase("v1"), Models: []string{model}, Ciphertext: backCipher}, "", store.EgressActor{UserID: other.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.send(t, "PUT", route, map[string]any{"api_key": otherToken}, cookie, http.StatusOK)
	w := send()
	if w.Code != http.StatusOK || calls.Load() != 3 {
		t.Fatalf("two hops: %d %s, calls=%d", w.Code, w.Body, calls.Load())
	}
	var middle, terminal int
	err = s.store.DB().QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE u.api_key_id=$1 AND u.upstream_account_id=$2 AND b.charged_usd=0),
		count(*) FILTER(WHERE u.api_key_id=$3 AND u.upstream_account_id=$4 AND b.charged_usd>0)
		FROM usage_requests u JOIN billing_reservations b USING(request_id) WHERE b.state='settled' AND u.state='completed'`,
		otherKeyID, secondID, backKeyID, officialID).Scan(&middle, &terminal)
	if err != nil || middle != 1 || terminal != 1 {
		t.Fatalf("middle=%d terminal=%d: %v", middle, terminal, err)
	}

	noOfficial.Store(true)
	w = send()
	if w.Code < 400 || calls.Load() != 3 {
		t.Fatalf("exhausted chain: %d %s, calls=%d", w.Code, w.Body, calls.Load())
	}
	var leases int
	if err := s.store.DB().QueryRowContext(ctx, "SELECT count(*) FROM concurrency_leases").Scan(&leases); err != nil || leases != 0 {
		t.Fatalf("leases after exhausted chain=%d: %v", leases, err)
	}
}
