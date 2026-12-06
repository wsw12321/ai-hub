package store

import (
	"testing"
	"time"
)

func TestSubscriptionRefundTenths(t *testing.T) {
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	duration := 24 * time.Hour
	end := start.Add(duration)
	cases := []struct {
		elapsed time.Duration
		want    int
	}{
		{-1, 10},
		{0, 10},
		{duration / 10, 10},
		{duration/10 + time.Microsecond, 8},
		{duration * 11 / 100, 8},
		{duration * 35 / 100, 6},
		{duration * 90 / 100, 1},
		{duration*90/100 + time.Microsecond, 0},
		{duration, 0},
	}
	for _, test := range cases {
		if got := subscriptionRefundTenths(start, end, start.Add(test.elapsed)); got != test.want {
			t.Errorf("at %v: refund %d tenths, want %d", test.elapsed, got, test.want)
		}
	}
}

func TestRefundAmountAtLedgerPrecision(t *testing.T) {
	got, err := proratedRefundAmount("1.234567890123", 8, 1)
	if err != nil || got != "0.987654312098" {
		t.Fatalf("prorated refund = %s, %v", got, err)
	}
	for copyIndex, wantExtra := range []int{2, 1, 0} {
		unit, extra, err := splitSellerIncome("1.000000000005", 2, 3, copyIndex)
		if err != nil || unit != "0.166666666667" || extra != wantExtra {
			t.Errorf("copy %d: seller unit = %s, extra periods = %d, err = %v", copyIndex, unit, extra, err)
		}
	}
}
