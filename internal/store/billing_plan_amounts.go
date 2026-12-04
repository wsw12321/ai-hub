package store

import (
	"fmt"
	"math/big"
	"slices"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

// BillingPlanAmountTier applies to the chosen price of one subscription period
// when it strictly exceeds ThresholdUSD. The highest matching threshold wins.
type BillingPlanAmountTier struct {
	ThresholdUSD string `json:"threshold_usd"`
	Multiplier   string `json:"multiplier"`
}

func normalizeBillingPlanAmountTiers(input []BillingPlanAmountTier) ([]BillingPlanAmountTier, error) {
	tiers := make([]BillingPlanAmountTier, 0, len(input))
	thresholds := make(map[string]*big.Rat, len(input))
	for _, tier := range input {
		threshold, err := decimal.ParsePrice(tier.ThresholdUSD)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid plan amount threshold", ErrInvalid)
		}
		if _, exists := thresholds[threshold]; exists {
			return nil, fmt.Errorf("%w: duplicate plan amount threshold", ErrInvalid)
		}
		multiplier, err := decimal.ParseMultiplier(tier.Multiplier)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid plan amount multiplier", ErrInvalid)
		}
		thresholds[threshold], _ = new(big.Rat).SetString(threshold)
		tiers = append(tiers, BillingPlanAmountTier{ThresholdUSD: threshold, Multiplier: multiplier})
	}
	slices.SortFunc(tiers, func(a, b BillingPlanAmountTier) int {
		return thresholds[a.ThresholdUSD].Cmp(thresholds[b.ThresholdUSD])
	})
	return tiers, nil
}

// quoteBillingPlanAmount fills in the purchase terms for the immutable
// entitlement and ledger snapshots without altering the live plan definition.
func quoteBillingPlanAmount(plan BillingPlan, amountUSD string) (BillingPlan, error) {
	if len(plan.AmountTiers) == 0 {
		if amountUSD != "" {
			return BillingPlan{}, fmt.Errorf("%w: fixed-price plan cannot accept a custom amount", ErrInvalid)
		}
		return plan, nil
	}
	price, err := decimal.ParsePositivePrice(amountUSD)
	if err != nil {
		return BillingPlan{}, fmt.Errorf("%w: invalid custom plan amount", ErrInvalid)
	}
	amount, _ := new(big.Rat).SetString(price)
	multiplier := "1"
	for _, tier := range plan.AmountTiers {
		threshold, err := billingRat(tier.ThresholdUSD)
		if err != nil {
			return BillingPlan{}, err
		}
		if amount.Cmp(threshold) <= 0 {
			break
		}
		multiplier = tier.Multiplier
	}
	factor, err := billingRat(multiplier)
	if err != nil {
		return BillingPlan{}, err
	}
	allowance := new(big.Rat).Mul(amount, factor).FloatString(decimal.AmountScale)
	if _, err := decimal.ParsePositivePrice(allowance); err != nil {
		return BillingPlan{}, fmt.Errorf("%w: custom plan allowance outside supported range", ErrInvalid)
	}
	plan.PriceUSD = price
	plan.AllowanceUSD = allowance
	return plan, nil
}
