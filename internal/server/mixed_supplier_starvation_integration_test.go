//go:build integration

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/wsw/codex-gateway/internal/config"
	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/security"
	"github.com/wsw/codex-gateway/internal/store"
)

// Every official account is full in CPA while an API key supplier has spare
// slots. The supplier has more recent spend, so weighted selection offers the
// full official accounts first. The request must still reach the supplier.
func TestMixedRoutingReachesSupplierBehindFullOfficialAccounts(t *testing.T) {
	f := newInvitationHTTPFixture(t)
	s, ctx := f.s, t.Context()
	member, _, _ := profileHTTPMember(t, f, "mixed-starvation")
	const model, supplierID = "gpt-6.1-sol", "9999999999999999"
	officialIDs := []string{"1111111111111111", "2222222222222222", "3333333333333333", "4444444444444444"}
	pepper := []byte(strings.Repeat("k", 32))
	s.config.KeyPepper, s.config.APIKeyEncryptionKey = pepper, pepper
	s.config.BodyLimit = 1 << 20
	s.config.SuppliersEnabled = true
	s.config.Limits = config.Limits{KeyRPM: 100, UserRPM: 100, KeyConcurrent: 8, UserConcurrent: 8, GlobalConcurrent: 16, KeyRequestsPerDay: 100}
	var err error
	if s.config.UsagePricing, err = config.DefaultUsagePricing(); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SyncModelAccessCatalog(ctx, s.config.UsagePricing.ManageableModelNames()); err != nil {
		t.Fatal(err)
	}
	device, err := s.store.CreateDevice(ctx, store.CreateDeviceParams{UserID: member.ID, Name: "caller"})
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
	keyCipher, err := security.EncryptAPIKeySecret(pepper, member.ID, key.PublicID, key.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.CreateAPIKey(ctx, store.CreateAPIKeyParams{UserID: member.ID, DeviceID: device.ID, Name: "caller",
		PublicID: key.PublicID, KeyPrefix: key.Prefix, KeyHash: hash[:], SecretCiphertext: keyCipher, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// A platform supplier with plenty of slots. Its base URL is not local and
	// the test has no account-egress, so a dispatch to it ends with
	// supplier_egress_unavailable: enough to see that it was tried.
	supplierCipher, err := security.EncryptSupplierKey(pepper, supplierID, "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.WithUpstreamProvider("codex").CreateModelSupplier(ctx, store.ModelSupplier{ID: supplierID, Provider: "codex",
		BaseURL: "https://supplier.example/v1", Models: []string{model}, Ciphertext: supplierCipher}, "", store.EgressActor{UserID: f.owner.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB().ExecContext(ctx, `UPDATE upstream_accounts SET concurrent_limit=1000 WHERE id=$1`, supplierID); err != nil {
		t.Fatal(err)
	}
	for _, id := range officialIDs {
		if _, err := s.store.DB().ExecContext(ctx, `INSERT INTO upstream_accounts(id,provider,status,credential_kind) VALUES($1,'codex','available','oauth')`, id); err != nil {
			t.Fatal(err)
		}
	}
	// The supplier served the overflow earlier, so it has the smallest
	// allocation deficit and is offered last.
	if _, err := s.store.DB().ExecContext(ctx, `INSERT INTO billing_ledger_entries
		(user_id, entry_type, amount_usd, cash_delta_usd, request_id, upstream_account_id,
		 model, actual_cost_usd, charged_usd, group_charged_usd, personal_charged_usd, uncovered_usd, usage_requested_at, created_at)
		VALUES ($1,'usage_charge',1,0,'mixed-starvation-history',$2,$3,1,0,0,0,1,now()-interval '1 hour',now()-interval '1 hour')`,
		member.ID, supplierID, model); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.AdjustUserBalance(ctx, store.AdjustUserBalanceParams{BillingWriteParams: store.BillingWriteParams{
		OperationID: uuid.NewString(), ActorUserID: f.owner.ID, Reason: "test credit"}, UserID: member.ID, USDAmount: "10"}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var tried []string
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pluginPath("upstream-accounts"):
			accounts := make([]gatewayproxy.UpstreamAccount, 0, len(officialIDs))
			for _, id := range officialIDs {
				accounts = append(accounts, gatewayproxy.UpstreamAccount{ID: id, DisplayName: "official", MaskedEmail: "o***@example.com", Plan: "unknown",
					Status: "available", CliproxyStatus: "active", GatewayManualStatus: "enabled", GatewayQuotaStatus: "available", LastSyncedAt: time.Now().UTC()})
			}
			writeJSON(w, 200, map[string]any{"accounts": accounts})
		case pluginPath("upstream-accounts/capabilities"):
			writeJSON(w, 200, map[string]string{"protocol": gatewayproxy.AccountAccessProtocolV1, "group_upstream_account_scope": gatewayproxy.GroupUpstreamAccountScopeV1})
		case pluginPath("upstream-accounts/funding-layers"):
			writeJSON(w, 200, map[string]string{"protocol": gatewayproxy.GroupUpstreamAccountLayersV1})
		case "/v1/responses":
			// The plugin's answer when the one account it was pinned to has no
			// free slot: an immediate 429, before any upstream call.
			var groups []struct {
				AccountIDs []string `json:"account_ids"`
			}
			_ = json.Unmarshal([]byte(r.Header.Get("X-Codex-Gateway-Groups")), &groups)
			mu.Lock()
			for _, group := range groups {
				tried = append(tried, group.AccountIDs...)
			}
			mu.Unlock()
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]string{
				"type": "rate_limit_error", "code": "upstream_concurrency_exceeded", "message": "upstream_concurrency_exceeded"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer cpa.Close()
	u, _ := url.Parse(cpa.URL)
	s.upstream = withManagement(gatewayproxy.New(u, "fixture"))
	useLedger(s, s.upstream)
	s.anthropic, s.antigravity = nil, nil

	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"`+model+`","input":"hello","prompt_cache_key":"new-chat"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key.Token)
	w := httptest.NewRecorder()
	started := time.Now()
	s.Handler().ServeHTTP(w, r)
	elapsed := time.Since(started)

	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("status=%d code=%s elapsed=%s official accounts tried=%v", w.Code, body.Error.Code, elapsed.Round(time.Millisecond), tried)
	if body.Error.Code == "upstream_concurrency_exceeded" {
		t.Fatalf("request ended with 429 upstream_concurrency_exceeded after %d full official accounts; the supplier with free slots was never tried", len(tried))
	}
	if body.Error.Code != "supplier_egress_unavailable" {
		t.Fatalf("want the supplier dispatch to be attempted (supplier_egress_unavailable), got %d %s", w.Code, w.Body)
	}
}
