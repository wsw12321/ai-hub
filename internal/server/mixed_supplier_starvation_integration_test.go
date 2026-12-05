//go:build integration

package server

import (
	"encoding/json"
	"fmt"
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

// An API key supplier with free slots has more recent spend than every
// official account, so weighted selection offers it last.
func TestMixedRoutingReachesSupplierBehindFullOfficialAccounts(t *testing.T) {
	t.Run("full official accounts do not use up attempts", func(t *testing.T) {
		// CPA refuses each pinned account at once: every slot is taken.
		code, tried := runMixedSupplierOrdering(t, 6, http.StatusTooManyRequests, "upstream_concurrency_exceeded")
		if code != "supplier_egress_unavailable" || len(tried) != 6 {
			t.Fatalf("got %s after %d official accounts; want every full account offered and then the supplier", code, len(tried))
		}
	})
	t.Run("upstream failures keep the attempt limit", func(t *testing.T) {
		// These accounts reached the upstream and failed: each is a real attempt.
		code, tried := runMixedSupplierOrdering(t, 6, http.StatusInternalServerError, "server_error")
		if code != "server_error" || len(tried) != mixedDispatchAttempts {
			t.Fatalf("got %s after %d official accounts; want the upstream failure after %d attempts", code, len(tried), mixedDispatchAttempts)
		}
	})
}

// runMixedSupplierOrdering sends one new-conversation request while every
// official account answers with status and code. It returns the request's
// error code and the official accounts CPA was asked to use, in order.
func runMixedSupplierOrdering(t *testing.T, officialCount, status int, code string) (string, []string) {
	t.Helper()
	f := newInvitationHTTPFixture(t)
	s, ctx := f.s, t.Context()
	member, _, _ := profileHTTPMember(t, f, "mixed-ordering")
	const model, supplierID = "gpt-6.1-sol", "9999999999999999"
	officialIDs := make([]string, officialCount)
	for i := range officialIDs {
		officialIDs[i] = fmt.Sprintf("%016d", i+1)
	}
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
	// The supplier served earlier overflow, so it has the smallest allocation
	// deficit and is offered last.
	if _, err := s.store.DB().ExecContext(ctx, `INSERT INTO billing_ledger_entries
		(user_id, entry_type, amount_usd, cash_delta_usd, request_id, upstream_account_id,
		 model, actual_cost_usd, charged_usd, group_charged_usd, personal_charged_usd, uncovered_usd, usage_requested_at, created_at)
		VALUES ($1,'usage_charge',1,0,'mixed-ordering-history',$2,$3,1,0,0,0,1,now()-interval '1 hour',now()-interval '1 hour')`,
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
			var groups []struct {
				AccountIDs []string `json:"account_ids"`
			}
			_ = json.Unmarshal([]byte(r.Header.Get("X-Codex-Gateway-Groups")), &groups)
			mu.Lock()
			for _, group := range groups {
				tried = append(tried, group.AccountIDs...)
			}
			mu.Unlock()
			writeJSON(w, status, map[string]any{"error": map[string]string{"type": "upstream_error", "code": code, "message": code}})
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
	s.Handler().ServeHTTP(w, r)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("status=%d code=%s official accounts tried=%v", w.Code, body.Error.Code, tried)
	for _, id := range tried {
		if id == supplierID {
			t.Fatalf("the supplier was sent to CPA: %v", tried)
		}
	}
	return body.Error.Code, append([]string(nil), tried...)
}
