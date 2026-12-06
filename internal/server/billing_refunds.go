package server

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/store"
)

type billingRefundRepository interface {
	QuoteBillingSubscriptionRefund(context.Context, string, string, time.Time) (store.BillingRefundQuote, error)
	RefundBillingSubscription(context.Context, store.RefundBillingSubscriptionParams) (store.BillingRefundResult, error)
}

func (s *Server) billingRefundStorage() billingRefundRepository {
	if s.billingRefundRepo != nil {
		return s.billingRefundRepo
	}
	return s.store
}

func (s *Server) quoteBillingSubscriptionRefund(w http.ResponseWriter, r *http.Request) {
	subscriptionID := r.PathValue("subscription_id")
	if !validBillingResourceID(subscriptionID) || r.URL.RawQuery != "" {
		s.billingInputError(w, r)
		return
	}
	quote, err := s.billingRefundStorage().QuoteBillingSubscriptionRefund(r.Context(), userFrom(r.Context()).ID, subscriptionID, time.Now().UTC())
	if err != nil {
		s.billingRefundError(w, r, "quote billing subscription refund", err)
		return
	}
	writeJSON(w, http.StatusOK, quote)
}

func (s *Server) refundBillingSubscription(w http.ResponseWriter, r *http.Request) {
	subscriptionID := r.PathValue("subscription_id")
	if !validBillingResourceID(subscriptionID) || r.URL.RawQuery != "" {
		s.billingInputError(w, r)
		return
	}
	var operationID, quoteToken string
	if !s.decodeBillingPlanFields(w, r, map[string]any{
		"operation_id": &operationID, "quote_token": &quoteToken,
	}) {
		return
	}
	const reason = "用户申请套餐退款"
	if _, err := hex.DecodeString(quoteToken); len(quoteToken) != 64 || err != nil || validateBillingOperation(operationID, reason) != nil {
		s.billingInputError(w, r)
		return
	}
	result, err := s.billingRefundStorage().RefundBillingSubscription(r.Context(), store.RefundBillingSubscriptionParams{
		BillingWriteParams: s.billingWriteParams(r, operationID, reason),
		UserID:             userFrom(r.Context()).ID,
		SubscriptionID:     subscriptionID,
		QuoteToken:         quoteToken,
	})
	if err != nil {
		s.billingRefundError(w, r, "refund billing subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) billingRefundError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	switch {
	case errors.Is(err, store.ErrBillingRefundUnavailable):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_refund_unavailable", "当前订阅没有可退款的周期，或缺少原始成交记录")
	case errors.Is(err, store.ErrBillingRefundPendingUsage):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_refund_pending_usage", "该订阅还有待结算的请求，请等待结算后重试")
	case errors.Is(err, store.ErrBillingRefundChanged):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_refund_changed", "退款金额或可退权益已变化，请重新确认")
	default:
		s.billingStoreError(w, r, operation, err)
	}
}
