package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

const refundTestSubscriptionID = "550e8400-e29b-41d4-a716-446655440001"
const refundTestPath = "/admin/billing/me/subscriptions/" + refundTestSubscriptionID + "/refunds"

type billingRefundTestRepository struct {
	quote      store.BillingRefundQuote
	quoteCalls [][2]string
	refunds    []store.RefundBillingSubscriptionParams
	err        error
}

func (r *billingRefundTestRepository) QuoteBillingSubscriptionRefund(_ context.Context, userID, subscriptionID string, _ time.Time) (store.BillingRefundQuote, error) {
	r.quoteCalls = append(r.quoteCalls, [2]string{userID, subscriptionID})
	return r.quote, r.err
}

func (r *billingRefundTestRepository) RefundBillingSubscription(_ context.Context, params store.RefundBillingSubscriptionParams) (store.BillingRefundResult, error) {
	r.refunds = append(r.refunds, params)
	return store.BillingRefundResult{
		BillingRefundQuote: r.quote,
		BalanceUSD:         "-1.000000000001",
	}, r.err
}

func TestBillingRefundRoutesUseSessionOwnerAndOriginalQuote(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
	token := strings.Repeat("a", 64)
	repo := &billingRefundTestRepository{quote: store.BillingRefundQuote{
		SubscriptionID: refundTestSubscriptionID, AmountUSD: "2.123456789123", QuoteToken: token, PeriodCount: 2,
	}}
	s.billingRefundRepo = repo
	body := `{"operation_id":"` + planTestOperationID + `","quote_token":"` + token + `"}`
	for _, test := range []struct {
		name, method, path, body, code string
		withSession                    bool
		status                         int
	}{
		{"require session", "GET", refundTestPath, "", "session_required", false, 401},
		{"reject buyer query", "GET", refundTestPath + "?user_id=someone", "", "invalid_billing_operation", true, 400},
		{"quote", "GET", refundTestPath, "", "2.123456789123", true, 200},
		{"reject buyer override", "POST", refundTestPath, strings.TrimSuffix(body, "}") + `,"user_id":"someone"}`, "invalid_json", true, 400},
		{"reject amount override", "POST", refundTestPath, strings.TrimSuffix(body, "}") + `,"amount_usd":"100"}`, "invalid_json", true, 400},
		{"reject duplicate token", "POST", refundTestPath, strings.TrimSuffix(body, "}") + `,"quote_token":"other"}`, "invalid_json", true, 400},
		{"reject malformed token", "POST", refundTestPath, strings.Replace(body, token, "bad", 1), "invalid_billing_operation", true, 400},
		{"refund", "POST", refundTestPath, body, "-1.000000000001", true, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := billingPlanTestRequest(test.method, test.path, test.body)
			if test.withSession {
				addBillingSourceTestSession(t, r)
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
			if test.status == 200 && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("cached refund response: %q", w.Header().Get("Cache-Control"))
			}
		})
	}
	if len(repo.quoteCalls) != 1 || repo.quoteCalls[0] != [2]string{"self-1", refundTestSubscriptionID} {
		t.Fatalf("quote calls: %v", repo.quoteCalls)
	}
	if len(repo.refunds) != 1 {
		t.Fatalf("refund calls: %v", repo.refunds)
	}
	refund := repo.refunds[0]
	if refund.UserID != "self-1" || refund.ActorUserID != "self-1" || refund.ActorSessionID != "session-1" ||
		refund.SubscriptionID != refundTestSubscriptionID || refund.QuoteToken != token || refund.OperationID != planTestOperationID {
		t.Fatalf("refund input: %+v", refund)
	}
}

func TestBillingRefundErrors(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{store.ErrNotFound, http.StatusNotFound, "billing_resource_not_found"},
		{store.ErrBillingRefundChanged, http.StatusConflict, "billing_refund_changed"},
		{store.ErrBillingRefundUnavailable, http.StatusConflict, "billing_refund_unavailable"},
		{store.ErrBillingRefundPendingUsage, http.StatusConflict, "billing_refund_pending_usage"},
		{store.ErrBillingOperationCleaned, http.StatusConflict, "billing_operation_cleaned"},
		{errors.New("db connection died"), http.StatusInternalServerError, "internal_error"},
	} {
		t.Run(test.code, func(t *testing.T) {
			now := time.Now()
			s, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
			s.billingRefundRepo = &billingRefundTestRepository{err: test.err}
			r := billingPlanTestRequest(http.MethodGet, refundTestPath, "")
			addBillingSourceTestSession(t, r)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body)
			}
		})
	}
}
