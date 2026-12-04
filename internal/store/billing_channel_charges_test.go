package store

import (
	"math/big"
	"testing"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

func TestDebitBillingSourceKeepsPricingExactUntilCharge(t *testing.T) {
	base, err := decimal.CalculateCostExact(1, 0, 0, "0.0000002", "0", "0", "2")
	if err != nil {
		t.Fatal(err)
	}
	channel := fundingChannel{ID: "official", Multiplier: "2"}
	if debit, err := debitBillingSource(base, "1.000000000000", channel); err != nil ||
		debit != "0.000000000001" || base.Sign() != 0 {
		t.Fatalf("charge with both multipliers = %s, remaining = %s, err = %v", debit, base, err)
	}
}

func TestDebitBillingSourceConvertsPartialAllowanceAtItsOwnMultiplier(t *testing.T) {
	base := big.NewRat(1, 1)
	channel := fundingChannel{ID: "official", Multiplier: "3"}
	if debit, err := debitBillingSource(base, "1.000000000000", channel); err != nil ||
		debit != "1.000000000000" || base.Cmp(big.NewRat(2, 3)) != 0 {
		t.Fatalf("partial channel charge = %s, remaining = %s, err = %v", debit, base, err)
	}
	if debit, err := debitBillingSource(base, "0.666666666667", fundingChannel{}); err != nil ||
		debit != "0.666666666667" || base.Sign() != 0 {
		t.Fatalf("remaining 1x charge = %s, remaining = %s, err = %v", debit, base, err)
	}
}
