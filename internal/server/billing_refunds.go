package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

type billingRefundRepository interface {
	QuoteBillingSubscriptionRefund(context.Context, string, string, time.Time) (store.BillingSubscriptionRefundQuote, error)
	RefundBillingSubscription(context.Context, store.RefundBillingSubscriptionParams) (store.BillingSubscriptionRefund, error)
}

func (s *Server) billingRefundStorage() billingRefundRepository {
	if s.billingRefundRepo != nil {
		return s.billingRefundRepo
	}
	return s.store
}

func (s *Server) quoteBillingSubscriptionRefund(w http.ResponseWriter, r *http.Request) {
	quote, err := s.billingRefundStorage().QuoteBillingSubscriptionRefund(
		r.Context(), userFrom(r.Context()).ID, r.PathValue("subscription_id"), time.Now().UTC())
	if err != nil {
		s.billingStoreError(w, r, "quote billing subscription refund", err)
		return
	}
	writeJSON(w, http.StatusOK, quote)
}

func (s *Server) refundBillingSubscription(w http.ResponseWriter, r *http.Request) {
	var input struct {
		OperationID string `json:"operation_id"`
		Reason      string `json:"reason"`
		QuoteToken  string `json:"quote_token"`
	}
	if !s.decodeBillingPlanFields(w, r, map[string]any{
		"operation_id": &input.OperationID,
		"reason":       &input.Reason,
		"quote_token":  &input.QuoteToken,
	}) {
		return
	}
	if strings.TrimSpace(input.Reason) == "" {
		input.Reason = "用户申请订阅退款"
	}
	if validateBillingOperation(input.OperationID, input.Reason) != nil || input.QuoteToken == "" || len(input.QuoteToken) > 4096 {
		s.billingInputError(w, r)
		return
	}
	result, err := s.billingRefundStorage().RefundBillingSubscription(r.Context(), store.RefundBillingSubscriptionParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, input.Reason),
		UserID:             userFrom(r.Context()).ID,
		SubscriptionID:     r.PathValue("subscription_id"),
		QuoteToken:         input.QuoteToken,
	})
	if err != nil {
		s.billingStoreError(w, r, "refund billing subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
