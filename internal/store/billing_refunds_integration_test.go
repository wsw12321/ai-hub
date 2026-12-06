//go:build integration

package store

import (
	"errors"
	"testing"
	"time"
)

func TestSubscriptionRefundQuoteAndReplayPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "100")
	plan := f.plan(t, BillingTierDay, 1)
	purchase, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	id := purchase.Subscription.ID
	quoteAt := func(elapsed time.Duration) BillingSubscriptionRefundQuote {
		t.Helper()
		quote, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, f.now.Add(elapsed))
		if err != nil {
			t.Fatal(err)
		}
		return quote
	}
	const day = 24 * time.Hour
	grace := quoteAt(day / 10)
	if !grace.Eligible || grace.AmountUSD != "6.000000000000" || grace.CurrentPeriodRefundTenths != 10 {
		t.Fatalf("refund at 10%% = %+v", grace)
	}
	quote := quoteAt(day * 11 / 100)
	if !quote.Eligible || quote.PeriodCount != 3 || quote.FuturePeriodCount != 2 ||
		quote.CurrentPeriodRefundTenths != 8 || quote.AmountUSD != "5.600000000000" {
		t.Fatalf("refund at 11%% = %+v", quote)
	}
	params := RefundBillingSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "refund subscription", f.now.Add(3*day/4)),
		UserID:             f.user.ID, SubscriptionID: id, QuoteToken: quote.QuoteToken,
	}
	if _, err := f.s.RefundBillingSubscription(f.ctx, params); !errors.Is(err, ErrBillingRefundQuoteChanged) {
		t.Fatalf("refund with stale quote: %v", err)
	}
	params.At = f.now.Add(day * 11 / 100)
	refund, err := f.s.RefundBillingSubscription(f.ctx, params)
	if err != nil || refund.BalanceUSD != "99.600000000000" || refund.Subscription.Enabled ||
		refund.Ledger.CashDeltaUSD != "5.600000000000" {
		t.Fatalf("confirm refund = %+v, %v", refund, err)
	}
	params.At = f.now.Add(2 * day)
	replay, err := f.s.RefundBillingSubscription(f.ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, refund, replay)
	if quoteAfter := quoteAt(day * 11 / 100); quoteAfter.Eligible {
		t.Fatalf("refunded subscription eligible again: %+v", quoteAfter)
	}
}

func TestSubscriptionRefundPendingAndUsedCyclePostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "100")
	plan := f.plan(t, BillingTierDay, 2)
	purchase, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	id := purchase.Subscription.ID
	quote, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, f.now)
	if err != nil || !quote.Eligible {
		t.Fatalf("initial quote = %+v, %v", quote, err)
	}
	const requestID = "refund-pending-subscription-charge"
	if _, err := f.s.ReserveBilling(f.ctx, billingSourcePreferenceReservation(f.user, f.key, requestID, f.now)); err != nil {
		t.Fatal(err)
	}
	params := RefundBillingSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "refund used subscription", f.now),
		UserID:             f.user.ID, SubscriptionID: id, QuoteToken: quote.QuoteToken,
	}
	if _, err := f.s.RefundBillingSubscription(f.ctx, params); !errors.Is(err, ErrBillingRefundPendingUsage) {
		t.Fatalf("refund with pending usage: %v", err)
	}
	billingIntegrationComplete(t, f.ctx, f.s, f.user, f.device, f.key, requestID, f.now, 1_000_000, "billing-priced-model")
	if _, err := f.s.SettleBilling(f.ctx, requestID, f.now); err != nil {
		t.Fatal(err)
	}
	quote, err = f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, f.now)
	if err != nil || !quote.Eligible || quote.AmountUSD != "4.000000000000" ||
		quote.PeriodCount != 2 || quote.FuturePeriodCount != 2 || quote.CurrentPeriodRefundTenths != 0 {
		t.Fatalf("future-only refund quote = %+v, %v", quote, err)
	}
	params.QuoteToken = quote.QuoteToken
	refund, err := f.s.RefundBillingSubscription(f.ctx, params)
	sub := refund.Subscription
	if err != nil || !sub.Enabled || sub.PeriodCount != 1 || sub.RemainingUSD != "9.000000000000" ||
		len(sub.Entitlements) != 1 || sub.Entitlements[0].PeriodCount != 1 || !sub.ExpiresAt.Equal(f.now.Add(24*time.Hour)) {
		t.Fatalf("future-only refund = %+v, %v", refund, err)
	}
	renewal, err := f.s.RenewBillingSubscription(f.ctx, f.renewal(t, plan, sub, 2))
	if err != nil || renewal.Subscription.PeriodCount != 3 || len(renewal.Subscription.Entitlements) != 2 ||
		renewal.Subscription.Entitlements[1].FirstPeriodNumber != 2 {
		t.Fatalf("renewal after refund = %+v, %v", renewal, err)
	}
	quote, err = f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, f.now.Add(2*24*time.Hour))
	if err != nil || quote.Eligible || quote.IneligibleReason != refundMinimum ||
		quote.PeriodCount != 1 || quote.MinPeriodCount != 2 {
		t.Fatalf("minimum refund eligibility = %+v, %v", quote, err)
	}
}

func TestDisabledSubscriptionRefundKeepsClosedPeriodPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "100")
	plan := f.plan(t, BillingTierDay, 1)
	purchase, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	id := purchase.Subscription.ID
	disabledAt := f.now.Add(time.Hour)
	if _, err := f.s.DeleteSubscription(f.ctx, DeleteSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "disable", disabledAt),
		UserID:             f.user.ID, SubscriptionID: id,
	}); err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(24*time.Hour + 24*time.Hour*11/100)
	quote, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, at)
	if err != nil || !quote.Eligible || quote.AmountUSD != "3.600000000000" ||
		quote.FuturePeriodCount != 1 || quote.CurrentPeriodRefundTenths != 8 {
		t.Fatalf("disabled subscription quote = %+v, %v", quote, err)
	}
	refund, err := f.s.RefundBillingSubscription(f.ctx, RefundBillingSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "refund disabled", at),
		UserID:             f.user.ID, SubscriptionID: id, QuoteToken: quote.QuoteToken,
	})
	if err != nil || refund.Subscription.Enabled || refund.BalanceUSD != "97.600000000000" {
		t.Fatalf("disabled subscription refund = %+v, %v", refund, err)
	}
	var reason string
	var closedAt time.Time
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT close_reason,closed_at FROM billing_subscription_periods
		WHERE id=$1`, purchase.Subscription.PeriodID).Scan(&reason, &closedAt); err != nil {
		t.Fatal(err)
	}
	if reason != "disabled" || !closedAt.Equal(disabledAt) {
		t.Fatalf("closed period changed = %s %s", reason, closedAt)
	}
}

func TestMarketplaceSubscriptionRefundReversesFullSellerProceedsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "100")
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "refund-seller", UserRoleMember)
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true,commission_rate=.1 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id,credential_kind)
		VALUES('cafef00d4c5aa831','codex','available','shared',$1,'oauth')`, seller.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, seller.ID, "create seller plan", f.now),
		Name:               "Refund plan", PriceUSD: "2", Tier: BillingTierDay, AllowanceUSD: "10",
		ModelIDs: []string{"billing-priced-model"}, MinPeriodCount: 1, Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err = f.s.SubmitSellerPlan(f.ctx, PlanReviewWriteParams{
		PlanID: plan.ID, Version: plan.Version, ActorUserID: seller.ID, At: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err = f.s.ReviewSellerPlan(f.ctx, ReviewSellerPlanParams{
		PlanReviewWriteParams: PlanReviewWriteParams{PlanID: plan.ID, Version: plan.Version, ActorUserID: f.actor.ID, At: f.now},
		Approve:               true,
	})
	if err != nil {
		t.Fatal(err)
	}
	purchase, err := f.s.PurchaseBillingPlan(f.ctx, PurchaseBillingPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "buy seller plan", f.now),
		UserID:             f.user.ID, PlanID: plan.ID, PlanVersion: plan.Version, PeriodCount: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	adjustment, err := f.s.AdjustUserBalance(f.ctx, AdjustUserBalanceParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "seller spends income", f.now),
		UserID:             seller.ID, USDAmount: "-4.4",
	})
	if err != nil || adjustment.BalanceAfterUSD == nil || *adjustment.BalanceAfterUSD != "1.000000000000" {
		t.Fatalf("seller spend = %+v, %v", adjustment, err)
	}
	id := purchase.Subscription.ID
	at := f.now.Add(24 * time.Hour * 11 / 100)
	quote, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, id, at)
	if err != nil || !quote.Eligible || quote.AmountUSD != "5.600000000000" {
		t.Fatalf("seller plan quote = %+v, %v", quote, err)
	}
	refund, err := f.s.RefundBillingSubscription(f.ctx, RefundBillingSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "refund seller plan", at),
		UserID:             f.user.ID, SubscriptionID: id, QuoteToken: quote.QuoteToken,
	})
	if err != nil || refund.BalanceUSD != "99.600000000000" {
		t.Fatalf("seller plan refund = %+v, %v", refund, err)
	}
	var delta, balance string
	var private bool
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT cash_delta_usd::text,balance_after_usd::text,actor_user_id IS NULL
		FROM billing_ledger_entries WHERE user_id=$1 AND entry_type='plan_sale_refund'`, seller.ID).Scan(&delta, &balance, &private); err != nil {
		t.Fatal(err)
	}
	if delta != "-5.400000000000" || balance != "-4.400000000000" || !private {
		t.Fatalf("seller reversal = %s, %s, private=%v", delta, balance, private)
	}
}
