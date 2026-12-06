package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

const refundTestSubscriptionID = "550e8400-e29b-41d4-a716-446655440001"
const refundTestQuoteToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type billingRefundTestRepository struct {
	quote       store.BillingSubscriptionRefundQuote
	result      store.BillingSubscriptionRefund
	quoteUser   string
	quoteSub    string
	refundInput store.RefundBillingSubscriptionParams
	err         error
}

func (r *billingRefundTestRepository) QuoteBillingSubscriptionRefund(_ context.Context, userID, subscriptionID string, _ time.Time) (store.BillingSubscriptionRefundQuote, error) {
	r.quoteUser, r.quoteSub = userID, subscriptionID
	return r.quote, r.err
}

func (r *billingRefundTestRepository) RefundBillingSubscription(_ context.Context, params store.RefundBillingSubscriptionParams) (store.BillingSubscriptionRefund, error) {
	r.refundInput = params
	return r.result, r.err
}

func TestBillingSubscriptionRefundRoutesUseSelfAndRecentVerification(t *testing.T) {
	verified := time.Now().UTC()
	server, _ := newBillingSourceTestServer(t, store.UserRoleMember, &verified)
	repository := &billingRefundTestRepository{
		quote: store.BillingSubscriptionRefundQuote{
			SubscriptionID: refundTestSubscriptionID, QuoteToken: refundTestQuoteToken,
			PeriodCount: 2, MinPeriodCount: 1, AmountUSD: "4.000000000000",
			FuturePeriodCount: 2, Eligible: true,
		},
		result: store.BillingSubscriptionRefund{BalanceUSD: "9.000000000000"},
	}
	server.billingRefundRepo = repository

	get := httptest.NewRequest(http.MethodGet, "/admin/billing/me/subscriptions/"+refundTestSubscriptionID+"/refund", nil)
	addBillingSourceTestSession(t, get)
	getResponse := httptest.NewRecorder()
	server.mux.ServeHTTP(getResponse, get)
	if getResponse.Code != http.StatusOK || repository.quoteUser != "self-1" || repository.quoteSub != refundTestSubscriptionID {
		t.Fatalf("refund quote response = %d %s, quote target = %q / %q", getResponse.Code, getResponse.Body, repository.quoteUser, repository.quoteSub)
	}
	var quote store.BillingSubscriptionRefundQuote
	if err := json.Unmarshal(getResponse.Body.Bytes(), &quote); err != nil || quote.QuoteToken != refundTestQuoteToken || quote.AmountUSD != "4.000000000000" {
		t.Fatalf("refund quote body = %+v, %v", quote, err)
	}

	body := `{"operation_id":"550e8400-e29b-41d4-a716-446655440000","quote_token":"` + refundTestQuoteToken + `"}`
	post := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/subscriptions/"+refundTestSubscriptionID+"/refunds", body)
	addBillingSourceTestSession(t, post)
	postResponse := httptest.NewRecorder()
	server.mux.ServeHTTP(postResponse, post)
	if postResponse.Code != http.StatusOK || repository.refundInput.UserID != "self-1" || repository.refundInput.ActorUserID != "self-1" ||
		repository.refundInput.SubscriptionID != refundTestSubscriptionID || repository.refundInput.QuoteToken != refundTestQuoteToken ||
		repository.refundInput.Reason == "" || repository.refundInput.OperationID != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("refund response = %d %s, input = %+v", postResponse.Code, postResponse.Body, repository.refundInput)
	}
}

func TestBillingSubscriptionRefundErrorsHaveStableCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{store.ErrBillingRefundQuoteChanged, "billing_refund_quote_changed"},
		{store.ErrBillingRefundPendingUsage, "billing_refund_pending_usage"},
		{store.ErrBillingRefundIneligible, "billing_refund_ineligible"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			now := time.Now().UTC()
			server, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
			server.billingRefundRepo = &billingRefundTestRepository{err: tc.err}
			request := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/subscriptions/"+refundTestSubscriptionID+"/refunds",
				`{"operation_id":"550e8400-e29b-41d4-a716-446655440000","quote_token":"`+refundTestQuoteToken+`"}`)
			addBillingSourceTestSession(t, request)
			response := httptest.NewRecorder()
			server.mux.ServeHTTP(response, request)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), tc.code) {
				t.Fatalf("refund error response = %d %s, want %s", response.Code, response.Body, tc.code)
			}
		})
	}

	t.Run("expired verification is rejected", func(t *testing.T) {
		now := time.Now().UTC().Add(-6 * time.Minute)
		server, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
		repository := &billingRefundTestRepository{}
		server.billingRefundRepo = repository
		request := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/subscriptions/"+refundTestSubscriptionID+"/refunds",
			`{"operation_id":"550e8400-e29b-41d4-a716-446655440000","quote_token":"`+refundTestQuoteToken+`"}`)
		addBillingSourceTestSession(t, request)
		response := httptest.NewRecorder()
		server.mux.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "recent_identity_verification_required") ||
			repository.refundInput.OperationID != "" {
			t.Fatalf("unverified refund response = %d %s, params = %+v", response.Code, response.Body, repository.refundInput)
		}
	})

	t.Run("storage error remains internal", func(t *testing.T) {
		now := time.Now().UTC()
		server, _ := newBillingSourceTestServer(t, store.UserRoleMember, &now)
		server.billingRefundRepo = &billingRefundTestRepository{err: errors.New("database unavailable")}
		request := billingPlanTestRequest(http.MethodPost, "/admin/billing/me/subscriptions/"+refundTestSubscriptionID+"/refunds",
			`{"operation_id":"550e8400-e29b-41d4-a716-446655440000","quote_token":"`+refundTestQuoteToken+`"}`)
		addBillingSourceTestSession(t, request)
		response := httptest.NewRecorder()
		server.mux.ServeHTTP(response, request)
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "internal_error") {
			t.Fatalf("storage failure response = %d %s", response.Code, response.Body)
		}
	})
}
