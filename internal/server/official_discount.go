package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/wsw/codex-gateway/internal/billing"
	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/store"
)

const officialDiscountRequestBytes = 1 << 10

type officialDiscountRepository interface {
	SetOfficialDiscount(context.Context, store.OfficialDiscountWriteParams) (store.OfficialDiscount, error)
	OfficialDiscount(context.Context) (store.OfficialDiscount, error)
	BillingPromotions(context.Context) (store.BillingPromotions, error)
}

func (s *Server) officialDiscountStorage() officialDiscountRepository {
	if s.officialDiscountRepo != nil {
		return s.officialDiscountRepo
	}
	if s.store != nil {
		return s.store
	}
	return nil
}

func (s *Server) officialDiscountRoutes() {
	s.mux.Handle("PUT /admin/billing/official-discount", s.browserOrigin(s.requireRecentVerification(s.ownerOnly(http.HandlerFunc(s.setOfficialDiscount)))))
}

func (s *Server) setOfficialDiscount(w http.ResponseWriter, r *http.Request) {
	repository := s.officialDiscountStorage()
	if repository == nil {
		internalError(s, w, r, "set official discount", errors.New("official discount storage unavailable"))
		return
	}
	if !strictJSONRequest(r) {
		s.officialDiscountError(w, r, "decode official discount", store.ErrInvalid)
		return
	}
	var enabled *bool
	var revision *int64
	var ratio, operationID string
	if err := decodeExactJSONFields(r, officialDiscountRequestBytes, map[string]any{
		"enabled": &enabled, "ratio": &ratio, "revision": &revision, "operation_id": &operationID,
	}); err != nil {
		badJSON(w, r, err)
		return
	}
	canonical, err := billing.ParseDiscountRatio(ratio)
	if enabled == nil || revision == nil || *revision < 1 || err != nil || !validBillingResourceID(operationID) {
		s.officialDiscountError(w, r, "decode official discount", store.ErrInvalid)
		return
	}
	discount, err := repository.SetOfficialDiscount(r.Context(), store.OfficialDiscountWriteParams{
		BillingWriteParams: s.billingWriteParams(r, operationID, "官方折扣变更"),
		Enabled:            *enabled, Ratio: canonical, Revision: *revision,
	})
	if err != nil {
		s.officialDiscountError(w, r, "save official discount", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"official_discount": discount})
}

func (s *Server) officialDiscountError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	switch {
	// ErrBillingOperationCleaned wraps ErrConflict, so it must come first.
	case errors.Is(err, store.ErrBillingOperationCleaned):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_operation_cleaned", "此 operation_id 的历史账务已清理，禁止再次执行；请为新操作使用新的 ID")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "official_discount_conflict", "折扣设置已在其他页面修改，请刷新后重试")
	case errors.Is(err, store.ErrInvalid):
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid_request_error", "invalid_official_discount", "折扣比须大于 0 且不超过 1，最多 6 位小数")
	default:
		internalError(s, w, r, operation, err)
	}
}

// officialDiscountView returns the current discount for the plan catalog, or
// nil when it cannot be read: the catalog then shows list prices, and a
// purchase confirmed at a list price is refused if a discount is in effect.
func (s *Server) officialDiscountView(ctx context.Context) *store.OfficialDiscount {
	repository := s.officialDiscountStorage()
	if repository == nil {
		return nil
	}
	discount, err := repository.OfficialDiscount(ctx)
	if err != nil {
		return nil
	}
	return &discount
}

// adminPromotionsState is the promotion banner's data for every signed-in
// user. A key is omitted when it cannot be read.
type adminPromotionsState struct {
	OfficialDiscount *store.OfficialDiscount `json:"official_discount,omitempty"`
	DefaultChannel   *store.BillingChannel   `json:"default_channel,omitempty"`
}

func (s *Server) promotionsState(ctx context.Context) adminPromotionsState {
	repository := s.officialDiscountStorage()
	if repository == nil {
		return adminPromotionsState{}
	}
	promotions, err := repository.BillingPromotions(ctx)
	if err != nil {
		return adminPromotionsState{}
	}
	return adminPromotionsState{OfficialDiscount: promotions.OfficialDiscount, DefaultChannel: promotions.DefaultChannel}
}
