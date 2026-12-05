package server

import (
	"context"
	"net/http"

	"github.com/wsw/codex-gateway/internal/store"
)

// A plan's merchant resets its purchased count: the Owner for an official
// plan, the seller for a member plan. The limit itself is set with the plan.

type planPurchaseRepository interface {
	ResetPlanPurchases(context.Context, store.ResetPlanPurchasesParams) (store.PlanPurchaseCounter, error)
}

func (s *Server) planPurchaseStorage() planPurchaseRepository {
	if s.planPurchaseRepo != nil {
		return s.planPurchaseRepo
	}
	return s.store
}

func (s *Server) planPurchaseRoutes() {
	s.mux.Handle("POST /admin/billing/plans/{plan_id}/purchases/reset",
		s.browserOrigin(s.requireRecentVerification(s.ownerOnly(http.HandlerFunc(s.resetPlatformPlanPurchases)))))
	s.mux.Handle("POST /admin/me/plans/{plan_id}/purchases/reset",
		s.browserOrigin(s.requireRecentVerification(s.requireMarketplaceOn(s.sellerOnly(s.resetMySellerPlanPurchases)))))
}

func (s *Server) resetPlatformPlanPurchases(w http.ResponseWriter, r *http.Request) {
	s.resetPlanPurchases(w, r, "")
}

func (s *Server) resetMySellerPlanPurchases(w http.ResponseWriter, r *http.Request) {
	s.resetPlanPurchases(w, r, userFrom(r.Context()).ID)
}

// resetPlanPurchases takes an empty JSON object: the reset has no options.
func (s *Server) resetPlanPurchases(w http.ResponseWriter, r *http.Request, seller string) {
	planID := r.PathValue("plan_id")
	if !validBillingResourceID(planID) {
		s.billingInputError(w, r)
		return
	}
	if !s.decodeBillingPlanFields(w, r, map[string]any{}) {
		return
	}
	reason := "Owner 重置官方套餐已购数量"
	if seller != "" {
		reason = "成员重置套餐已购数量"
	}
	counter, err := s.planPurchaseStorage().ResetPlanPurchases(r.Context(), store.ResetPlanPurchasesParams{
		BillingWriteParams: s.billingWriteParams(r, "", reason), PlanID: planID, SellerUserID: seller,
	})
	if err != nil {
		s.marketplacePlanError(w, r, "reset plan purchases", err)
		return
	}
	writeJSON(w, http.StatusOK, counter)
}

// validPlanPurchaseLimit checks an optional purchase limit from a plan write.
func validPlanPurchaseLimit(limit *int) bool {
	return limit == nil || (*limit >= 0 && *limit <= store.MaxPlanPurchaseLimit)
}
