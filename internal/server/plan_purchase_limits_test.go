package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

const planPurchaseTestPlanID = "550e8400-e29b-41d4-a716-446655440010"

type planPurchaseTestRepository struct {
	resets []store.ResetPlanPurchasesParams
	err    error
}

func (r *planPurchaseTestRepository) ResetPlanPurchases(_ context.Context, p store.ResetPlanPurchasesParams) (store.PlanPurchaseCounter, error) {
	r.resets = append(r.resets, p)
	remaining := int64(5)
	return store.PlanPurchaseCounter{PlanID: p.PlanID, PurchaseLimit: 5, PurchasesRemaining: &remaining}, r.err
}

type planPurchaseTestMarketplace struct{ enabled bool }

func (m planPurchaseTestMarketplace) MarketplaceSettings(context.Context) (store.MarketplaceSettings, error) {
	return store.MarketplaceSettings{Enabled: m.enabled}, nil
}

func (m planPurchaseTestMarketplace) SetMarketplaceSettings(context.Context, store.SetMarketplaceSettingsParams) (store.MarketplaceSettings, error) {
	return store.MarketplaceSettings{}, nil
}

func TestPlanPurchaseLimitIsOptionalAndBounded(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, &now)
	repo := &billingPlanTestRepository{}
	s.billingPlanRepo = repo
	for _, body := range []string{planTestCreate, strings.TrimSuffix(planTestCreate, "}") + `,"purchase_limit":0}`,
		strings.TrimSuffix(planTestCreate, "}") + `,"purchase_limit":1000000}`} {
		r := billingPlanTestRequest(http.MethodPost, "/admin/billing/plans", body)
		addBillingSourceTestSession(t, r)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", body, w.Code, w.Body)
		}
	}
	if repo.creates[0].PurchaseLimit != nil || *repo.creates[1].PurchaseLimit != 0 || *repo.creates[2].PurchaseLimit != 1000000 {
		t.Fatalf("purchase limits: %v %v %v", repo.creates[0].PurchaseLimit, repo.creates[1].PurchaseLimit, repo.creates[2].PurchaseLimit)
	}
	update := strings.TrimSuffix(planTestCreate, "}") + `,"version":2,"min_period_count":1,"active":true}`
	r := billingPlanTestRequest(http.MethodPut, "/admin/billing/plans/"+planPurchaseTestPlanID, update)
	addBillingSourceTestSession(t, r)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK || len(repo.updates) != 1 || repo.updates[0].PurchaseLimit != nil {
		t.Fatalf("an edit without a limit must keep the current one: %d %s %+v", w.Code, w.Body, repo.updates)
	}
	for _, bad := range []string{`-1`, `1000001`, `"5"`, `null`, `1.5`} {
		body := strings.TrimSuffix(planTestCreate, "}") + `,"purchase_limit":` + bad + `}`
		w := httptest.NewRecorder()
		if _, ok := s.decodeBillingPlan(w, billingPlanTestRequest(http.MethodPost, "/", body), false); ok || w.Code != http.StatusBadRequest {
			t.Fatalf("invalid platform limit %s accepted: %d", bad, w.Code)
		}
		seller := `{"operation_id":"` + planTestOperationID + `","name":"Mine","description":"","price_usd":"1","tier":"day","period_days":1,"allowance_usd":"2","model_ids":["gpt-test"],"min_period_count":1,"active":true,"purchase_limit":` + bad + `}`
		w = httptest.NewRecorder()
		if _, ok := s.decodeSellerPlan(w, billingPlanTestRequest(http.MethodPost, "/", seller), false); ok || w.Code != http.StatusBadRequest {
			t.Fatalf("invalid seller limit %s accepted: %d", bad, w.Code)
		}
	}
	seller := `{"operation_id":"` + planTestOperationID + `","name":"Mine","description":"","price_usd":"1","tier":"day","period_days":1,"allowance_usd":"2","model_ids":["gpt-test"],"min_period_count":1,"active":true,"purchase_limit":7}`
	input, ok := s.decodeSellerPlan(httptest.NewRecorder(), billingPlanTestRequest(http.MethodPost, "/", seller), false)
	if params := input.params(store.BillingWriteParams{}, ""); !ok || params.PurchaseLimit == nil || *params.PurchaseLimit != 7 {
		t.Fatalf("seller limit: %v %+v", ok, params.PurchaseLimit)
	}
}

func TestPlanPurchaseResetRoutesBelongToEachPlansMerchant(t *testing.T) {
	ownerPath := "/admin/billing/plans/" + planPurchaseTestPlanID + "/purchases/reset"
	sellerPath := "/admin/me/plans/" + planPurchaseTestPlanID + "/purchases/reset"
	for _, test := range []struct {
		name, role, path, body, code string
		marketplace                  bool
		status                       int
		seller                       string
	}{
		{name: "owner resets an official plan", role: store.UserRoleOwner, path: ownerPath, body: `{}`, status: 200},
		{name: "member cannot reset an official plan", role: store.UserRoleMember, path: ownerPath, body: `{}`, status: 403, code: "owner_required"},
		{name: "options are refused", role: store.UserRoleOwner, path: ownerPath, body: `{"purchased_count":3}`, status: 400, code: "invalid_json"},
		{name: "empty body is refused", role: store.UserRoleOwner, path: ownerPath, body: ``, status: 400},
		{name: "plan id must be a UUID", role: store.UserRoleOwner, path: "/admin/billing/plans/plan-1/purchases/reset", body: `{}`, status: 400, code: "invalid_billing_operation"},
		{name: "seller resets their plan", role: store.UserRoleMember, path: sellerPath, body: `{}`, marketplace: true, status: 200, seller: "self-1"},
		{name: "seller route is closed with the marketplace", role: store.UserRoleMember, path: sellerPath, body: `{}`, status: 404, code: "marketplace_disabled"},
		{name: "owner has no seller plans", role: store.UserRoleOwner, path: sellerPath, body: `{}`, marketplace: true, status: 403, code: "marketplace_member_only"},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Now()
			s, conn := newBillingSourceTestServer(t, test.role, &now)
			repo := &planPurchaseTestRepository{}
			s.planPurchaseRepo = repo
			s.marketplaceRepo = planPurchaseTestMarketplace{enabled: test.marketplace}
			r := billingPlanTestRequest(http.MethodPost, test.path, test.body)
			addBillingSourceTestSession(t, r)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) || len(conn.writes) != 0 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
			if test.status != http.StatusOK {
				if len(repo.resets) != 0 {
					t.Fatal("refused reset reached storage")
				}
				return
			}
			if len(repo.resets) != 1 || repo.resets[0].PlanID != planPurchaseTestPlanID || repo.resets[0].SellerUserID != test.seller ||
				repo.resets[0].ActorUserID != "self-1" || repo.resets[0].ActorSessionID != "session-1" {
				t.Fatalf("reset params: %+v", repo.resets)
			}
			var counter map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &counter); err != nil || counter["purchases_remaining"] != float64(5) {
				t.Fatalf("reset response: %s %v", w.Body, err)
			}
		})
	}
}

func TestPlanPurchasedCountIsShownOnlyToTheMerchant(t *testing.T) {
	since := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	remaining := int64(2)
	plan := store.BillingPlan{ID: "plan-1", Name: "Limited", Version: 1, PurchaseLimit: 5, PurchasedCount: 3,
		PurchasesCountedSince: &since, PurchasesRemaining: &remaining}
	for _, role := range []string{store.UserRoleOwner, store.UserRoleMember} {
		s, _ := newBillingSourceTestServer(t, role, nil)
		s.billingPlanRepo = &billingPlanTestRepository{plans: []store.BillingPlan{plan}}
		r := billingPlanTestRequest(http.MethodGet, "/admin/billing/plans", "")
		addBillingSourceTestSession(t, r)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		body := w.Body.String()
		owner := role == store.UserRoleOwner
		if w.Code != http.StatusOK || !strings.Contains(body, `"purchase_limit":5`) || !strings.Contains(body, `"purchases_remaining":2`) ||
			strings.Contains(body, `"purchased_count":3`) != owner || strings.Contains(body, "purchases_counted_since") != owner {
			t.Fatalf("%s catalog: %d %s", role, w.Code, body)
		}
	}
	// A purchase result never tells the buyer how many were bought.
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
	s.billingPlanRepo = &billingPlanTestRepository{transaction: store.BillingPlanTransaction{Plan: plan, Quantity: 1}}
	r := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/purchases", planTestPurchase)
	addBillingSourceTestSession(t, r)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "purchased_count") || !strings.Contains(w.Body.String(), `"purchases_remaining":2`) {
		t.Fatalf("purchase result: %d %s", w.Code, w.Body)
	}
}

func TestSoldOutPurchaseIsAConflictBuyersUnderstand(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
	s.billingPlanRepo = &billingPlanTestRepository{err: store.ErrPlanSoldOut}
	r := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/purchases", planTestPurchase)
	addBillingSourceTestSession(t, r)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "plan_sold_out") {
		t.Fatalf("sold out: %d %s", w.Code, w.Body)
	}
}
