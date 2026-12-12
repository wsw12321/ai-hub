package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/wsw/codex-gateway/internal/billing"
	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/store"
)

type billingPlanRepository interface {
	ListBillingPlans(context.Context, bool) ([]store.BillingPlan, error)
	CreateBillingPlan(context.Context, store.CreateBillingPlanParams) (store.BillingPlan, error)
	UpdateBillingPlan(context.Context, store.UpdateBillingPlanParams) (store.BillingPlan, error)
	DeleteBillingPlan(context.Context, store.DeleteBillingPlanParams) (store.BillingPlan, error)
	PurchaseBillingPlan(context.Context, store.PurchaseBillingPlanParams) (store.BillingPlanTransaction, error)
	RenewBillingSubscription(context.Context, store.RenewBillingSubscriptionParams) (store.BillingPlanTransaction, error)
}

func (s *Server) billingPlanStorage() billingPlanRepository {
	if s.billingPlanRepo != nil {
		return s.billingPlanRepo
	}
	return s.store
}

func (s *Server) billingPlans(w http.ResponseWriter, r *http.Request) {
	includeInactive := false
	query, err := parseBillingPlanQuery(r)
	if err != nil {
		s.billingInputError(w, r)
		return
	}
	if query {
		if userFrom(r.Context()).Role != store.UserRoleOwner {
			httpx.WriteError(w, r, http.StatusForbidden, "permission_error", "owner_required", "仅 Owner 可查询下架套餐")
			return
		}
		includeInactive = true
	}
	plans, err := s.billingPlanStorage().ListBillingPlans(r.Context(), includeInactive)
	if err != nil {
		s.billingStoreError(w, r, "list billing plans", err)
		return
	}
	if plans == nil {
		plans = []store.BillingPlan{}
	}
	// Members buy from this list: they see a plan's limit and what is left,
	// not how many were bought.
	if userFrom(r.Context()).Role != store.UserRoleOwner {
		for i := range plans {
			plans[i].HidePurchasedCount()
		}
	}
	response := map[string]any{"plans": plans}
	// The discount is optional: without it the dashboard shows list prices,
	// and the store refuses a purchase confirmed at the wrong ratio.
	if discount := s.officialDiscountView(r.Context()); discount != nil {
		response["official_discount"] = discount
	}
	writeJSON(w, http.StatusOK, response)
}

func parseBillingPlanQuery(r *http.Request) (bool, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return false, errInvalidBillingOperation
	}
	if len(query) == 0 && r.URL.RawQuery == "" {
		return false, nil
	}
	values, exists := query["include_inactive"]
	if len(query) != 1 || !exists || len(values) != 1 {
		return false, errInvalidBillingOperation
	}
	switch values[0] {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errInvalidBillingOperation
	}
}

type billingPlanInput struct {
	billingOperationInput
	Name           string
	ChannelID      string
	PriceUSD       string
	Tier           string
	PeriodDays     int
	ModelIDs       []string
	AllowanceUSD   string
	AmountTiers    []store.BillingPlanAmountTier
	MinPeriodCount *int
	Active         *bool
	Version        *int64
	PurchaseLimit  *int
}

func (s *Server) decodeBillingPlan(w http.ResponseWriter, r *http.Request, updating bool) (billingPlanInput, bool) {
	var input billingPlanInput
	var rawTiers []json.RawMessage
	fields := map[string]any{
		"operation_id": &input.OperationID, "reason": &input.Reason,
		"name": &input.Name, "price_usd": &input.PriceUSD, "channel_id": &input.ChannelID,
		"tier": &input.Tier, "allowance_usd": &input.AllowanceUSD,
		"amount_tiers": &rawTiers,
		"period_days":  &input.PeriodDays, "model_ids": &input.ModelIDs,
		"min_period_count": &input.MinPeriodCount, "active": &input.Active,
		"purchase_limit": &input.PurchaseLimit,
	}
	if updating {
		fields["version"] = &input.Version
	}
	if !s.decodeBillingPlanFields(w, r, fields) {
		return input, false
	}
	if validateBillingOperation(input.OperationID, input.Reason) != nil || !validBillingResourceID(input.ChannelID) ||
		!validPlanPurchaseLimit(input.PurchaseLimit) ||
		(input.MinPeriodCount != nil && (*input.MinPeriodCount < 1 || *input.MinPeriodCount > 99)) ||
		(updating && (input.Version == nil || *input.Version < 1 || input.MinPeriodCount == nil || input.Active == nil)) {
		s.billingInputError(w, r)
		return input, false
	}
	if !validBillingPeriod(input.Tier, input.PeriodDays) || !s.validBillingModels(input.ModelIDs) {
		s.billingInputError(w, r)
		return input, false
	}
	if len(rawTiers) != 0 && (input.PriceUSD != "" || input.AllowanceUSD != "") {
		s.billingInputError(w, r)
		return input, false
	}
	for _, raw := range rawTiers {
		var tier store.BillingPlanAmountTier
		if err := decodeExactJSONObject(json.NewDecoder(bytes.NewReader(raw)), map[string]any{"threshold_usd": &tier.ThresholdUSD, "multiplier": &tier.Multiplier}); err != nil {
			badJSON(w, r, err)
			return input, false
		}
		if tier.ThresholdUSD == "" || tier.Multiplier == "" {
			s.billingInputError(w, r)
			return input, false
		}
		input.AmountTiers = append(input.AmountTiers, tier)
	}
	return input, true
}

func (s *Server) createBillingPlan(w http.ResponseWriter, r *http.Request) {
	input, ok := s.decodeBillingPlan(w, r, false)
	if !ok {
		return
	}
	minPeriodCount, active := 1, false
	if input.MinPeriodCount != nil {
		minPeriodCount = *input.MinPeriodCount
	}
	if input.Active != nil {
		active = *input.Active
	}
	plan, err := s.billingPlanStorage().CreateBillingPlan(r.Context(), store.CreateBillingPlanParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, input.Reason),
		Name:               input.Name, PriceUSD: input.PriceUSD, Tier: input.Tier, AllowanceUSD: input.AllowanceUSD,
		PeriodDays: input.PeriodDays, ModelIDs: input.ModelIDs, ChannelID: input.ChannelID, AmountTiers: input.AmountTiers,
		MinPeriodCount: minPeriodCount, Active: active, PurchaseLimit: input.PurchaseLimit,
	})
	if err != nil {
		s.billingStoreError(w, r, "create billing plan", err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) updateBillingPlan(w http.ResponseWriter, r *http.Request) {
	input, ok := s.decodeBillingPlan(w, r, true)
	if !ok {
		return
	}
	plan, err := s.billingPlanStorage().UpdateBillingPlan(r.Context(), store.UpdateBillingPlanParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, input.Reason),
		PlanID:             r.PathValue("plan_id"), Version: *input.Version,
		Name: input.Name, PriceUSD: input.PriceUSD, Tier: input.Tier, AllowanceUSD: input.AllowanceUSD,
		PeriodDays: input.PeriodDays, ModelIDs: input.ModelIDs, ChannelID: input.ChannelID, AmountTiers: input.AmountTiers,
		MinPeriodCount: *input.MinPeriodCount, Active: *input.Active, PurchaseLimit: input.PurchaseLimit,
	})
	if err != nil {
		s.billingStoreError(w, r, "update billing plan", err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) deleteBillingPlan(w http.ResponseWriter, r *http.Request) {
	var input struct {
		OperationID string
		Reason      string
		Version     *int64
	}
	if !s.decodeBillingPlanFields(w, r, map[string]any{"operation_id": &input.OperationID, "reason": &input.Reason, "version": &input.Version}) {
		return
	}
	if validateBillingOperation(input.OperationID, input.Reason) != nil || input.Version == nil || *input.Version < 1 {
		s.billingInputError(w, r)
		return
	}
	value, err := s.billingPlanStorage().DeleteBillingPlan(r.Context(), store.DeleteBillingPlanParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, input.Reason), PlanID: r.PathValue("plan_id"), Version: *input.Version,
	})
	if err != nil {
		s.billingStoreError(w, r, "delete billing plan", err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

type billingPlanTransactionInput struct {
	OperationID               string
	PlanID                    string
	PlanVersion               *int64
	SubscriptionConfigVersion *int64
	PeriodCount               *int
	Quantity                  int
	AmountUSD                 string
	// AcknowledgeThirdParty is optional: a seller plan that a member's API
	// supplier may serve needs it.
	AcknowledgeThirdParty bool
	// DiscountRatio is optional: the official discount ratio the buyer saw,
	// in canonical form. Empty means none was sent, which the store reads as
	// "1".
	DiscountRatio string
}

func (s *Server) decodeBillingPlanTransaction(w http.ResponseWriter, r *http.Request, purchasing bool) (billingPlanTransactionInput, bool) {
	input := billingPlanTransactionInput{Quantity: 1}
	var amountUSD, discountRatio *string
	fields := map[string]any{
		"operation_id": &input.OperationID, "plan_version": &input.PlanVersion,
		"period_count": &input.PeriodCount, "acknowledge_third_party": &input.AcknowledgeThirdParty,
		"amount_usd": &amountUSD, "discount_ratio": &discountRatio,
	}
	if purchasing {
		fields["plan_id"] = &input.PlanID
		fields["quantity"] = &input.Quantity
	} else {
		fields["subscription_config_version"] = &input.SubscriptionConfigVersion
	}
	if !s.decodeBillingPlanFields(w, r, fields) {
		return input, false
	}
	if validateBillingOperation(input.OperationID, "套餐交易") != nil ||
		input.PlanVersion == nil || *input.PlanVersion < 1 ||
		(!purchasing && (input.SubscriptionConfigVersion == nil || *input.SubscriptionConfigVersion < 1)) ||
		input.PeriodCount == nil || *input.PeriodCount < 1 || *input.PeriodCount > 99 ||
		input.Quantity < 1 || input.Quantity > store.MaxBillingPlanQuantity ||
		(purchasing && input.PlanID == "") {
		s.billingInputError(w, r)
		return input, false
	}
	if amountUSD != nil {
		var err error
		input.AmountUSD, err = billing.ParsePositivePrice(*amountUSD)
		if err != nil {
			s.billingInputError(w, r)
			return input, false
		}
	}
	if discountRatio != nil {
		ratio, err := billing.ParseDiscountRatio(*discountRatio)
		if err != nil {
			s.billingInputError(w, r)
			return input, false
		}
		input.DiscountRatio = ratio
	}
	return input, true
}

func (s *Server) localSupplierSaleBases() []string {
	var bases []string
	for _, version := range []string{"v1", "v1beta"} {
		if base := s.localSupplierBase(version); base != "" {
			bases = append(bases, base)
		}
	}
	return bases
}

func (s *Server) purchaseBillingPlan(w http.ResponseWriter, r *http.Request) {
	input, ok := s.decodeBillingPlanTransaction(w, r, true)
	if !ok {
		return
	}
	result, err := s.billingPlanStorage().PurchaseBillingPlan(r.Context(), store.PurchaseBillingPlanParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, "用户购买套餐并新增订阅"),
		UserID:             userFrom(r.Context()).ID, PlanID: input.PlanID, PlanVersion: *input.PlanVersion,
		PeriodCount: *input.PeriodCount, AcknowledgeThirdParty: input.AcknowledgeThirdParty,
		Quantity: input.Quantity, AmountUSD: input.AmountUSD,
		LocalSupplierBases: s.localSupplierSaleBases(), DiscountRatio: input.DiscountRatio,
	})
	if err != nil {
		s.marketplacePlanError(w, r, "purchase billing plan", err)
		return
	}
	result.Plan.HidePurchasedCount()
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) renewBillingSubscription(w http.ResponseWriter, r *http.Request) {
	subscriptionID := r.PathValue("subscription_id")
	if !validBillingResourceID(subscriptionID) {
		s.billingInputError(w, r)
		return
	}
	input, ok := s.decodeBillingPlanTransaction(w, r, false)
	if !ok {
		return
	}
	result, err := s.billingPlanStorage().RenewBillingSubscription(r.Context(), store.RenewBillingSubscriptionParams{
		BillingWriteParams: s.billingWriteParams(r, input.OperationID, "用户续费已绑定套餐"),
		UserID:             userFrom(r.Context()).ID, SubscriptionID: subscriptionID, PlanVersion: *input.PlanVersion,
		SubscriptionConfigVersion: *input.SubscriptionConfigVersion, PeriodCount: *input.PeriodCount,
		AmountUSD:             input.AmountUSD,
		AcknowledgeThirdParty: input.AcknowledgeThirdParty,
		LocalSupplierBases:    s.localSupplierSaleBases(), DiscountRatio: input.DiscountRatio,
	})
	if err != nil {
		s.marketplacePlanError(w, r, "renew billing subscription", err)
		return
	}
	result.Plan.HidePurchasedCount()
	writeJSON(w, http.StatusOK, result)
}

// Exact names and duplicate rejection prevent alternate account, amount or
// confirmation fields from being silently accepted on financial writes.
func (s *Server) decodeBillingPlanFields(w http.ResponseWriter, r *http.Request, fields map[string]any) bool {
	if !strictJSONRequest(r) {
		s.billingInputError(w, r)
		return false
	}
	return decodeAllowedJSONFields(w, r, 32<<10, fields)
}

// decodeAllowedJSONFields rejects unknown, duplicate, case-folded and null
// fields. The caller decides which of the allowed fields are required.
func decodeAllowedJSONFields(w http.ResponseWriter, r *http.Request, limit int64, fields map[string]any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		badJSON(w, r, err)
		return false
	}
	seen := make(map[string]bool, len(fields))
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || seen[name] {
			badJSON(w, r, err)
			return false
		}
		seen[name] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			badJSON(w, r, err)
			return false
		}
		if string(raw) == "null" {
			badJSON(w, r, errors.New("null field"))
			return false
		}
		if err := json.Unmarshal(raw, fields[name]); err != nil {
			badJSON(w, r, err)
			return false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		badJSON(w, r, err)
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		badJSON(w, r, err)
		return false
	}
	return true
}
