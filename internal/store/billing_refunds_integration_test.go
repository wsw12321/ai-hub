//go:build integration

package store

import (
	"errors"
	"testing"
	"time"
)

func (f *billingPlanFixture) refundQuote(t *testing.T, subscriptionID string, at time.Time) BillingRefundQuote {
	t.Helper()
	quote, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, subscriptionID, at)
	if err != nil {
		t.Fatal(err)
	}
	return quote
}

func (f *billingPlanFixture) refundParams(t *testing.T, quote BillingRefundQuote, at time.Time) RefundBillingSubscriptionParams {
	t.Helper()
	return RefundBillingSubscriptionParams{
		BillingWriteParams: billingIntegrationWrite(t, f.user.ID, "refund subscription", at),
		UserID:             f.user.ID, SubscriptionID: quote.SubscriptionID, QuoteToken: quote.QuoteToken,
	}
}

func TestBillingRefundDiscountedPurchaseAndRenewalPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "20")
	p := f.plan(t, BillingTierDay, 1)
	setTestOfficialDiscount(t, f, true, "0.5")
	buy := f.purchase(t, p, 0, 2)
	buy.DiscountRatio, buy.Quantity = "0.5", 2
	purchased, err := f.s.PurchaseBillingPlan(f.ctx, buy)
	if err != nil {
		t.Fatal(err)
	}
	sub := purchased.Subscriptions[1]
	setTestOfficialDiscount(t, f, false, "0.5")
	renew := f.renewal(t, p, sub, 1)
	if _, err := f.s.RenewBillingSubscription(f.ctx, renew); err != nil {
		t.Fatal(err)
	}

	initial := f.refundQuote(t, sub.ID, f.now)
	if initial.PeriodCount != 3 || initial.AmountUSD != "4.000000000000" {
		t.Fatalf("initial quote = %+v", initial)
	}
	at := f.now.Add(24 * time.Hour * 11 / 100)
	stale := f.refundParams(t, initial, at)
	if _, err := f.s.RefundBillingSubscription(f.ctx, stale); !errors.Is(err, ErrBillingRefundChanged) {
		t.Fatalf("stale refund quote accepted: %v", err)
	}
	quote := f.refundQuote(t, sub.ID, at)
	if quote.AmountUSD != "3.800000000000" || quote.PeriodCount != 3 || len(quote.Periods) != 3 ||
		quote.Periods[0].Ratio != "0.8" || quote.Periods[1].Ratio != "1.0" || quote.Periods[2].Ratio != "1.0" || quote.ExpiresAt != nil {
		t.Fatalf("discounted refund quote = %+v", quote)
	}
	params := f.refundParams(t, quote, at)
	result, err := f.s.RefundBillingSubscription(f.ctx, params)
	if err != nil || result.Subscription.Enabled || result.Subscription.CanRenew || result.BalanceUSD != "17.800000000000" ||
		result.Ledger.CashDeltaUSD != quote.AmountUSD {
		t.Fatalf("refund = %+v, %v", result, err)
	}
	if replay, err := f.s.RefundBillingSubscription(f.ctx, params); err != nil || replay.Ledger.ID != result.Ledger.ID || replay.BalanceUSD != result.BalanceUSD {
		t.Fatalf("refund replay = %+v, %v", replay, err)
	}
	if _, err := f.s.RefundBillingSubscription(f.ctx, f.refundParams(t, quote, at)); !errors.Is(err, ErrBillingRefundUnavailable) {
		t.Fatalf("refund duplicated = %v", err)
	}
	otherCopy := f.refundQuote(t, purchased.Subscriptions[0].ID, at)
	if otherCopy.PeriodCount != 2 || otherCopy.AmountUSD != "1.800000000000" {
		t.Fatalf("other subscription changed = %+v", otherCopy)
	}
}

func TestBillingRefundKeepsUsedCurrentPeriodPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "10")
	p := f.plan(t, BillingTierDay, 1)
	bought, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, p, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	sub := bought.Subscription
	at := f.now.Add(time.Hour)
	beforeRequest := f.refundQuote(t, sub.ID, at)
	requestID := "refund-in-flight-request"
	billingIntegrationReserveAndComplete(t, f.ctx, f.s, f.user, f.device, f.key, requestID, at, 1_000_000, "1", "billing-priced-model")
	if _, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.user.ID, sub.ID, at); !errors.Is(err, ErrBillingRefundPendingUsage) {
		t.Fatalf("refund allowed while usage unsettled = %v", err)
	}
	if _, err := f.s.RefundBillingSubscription(f.ctx, f.refundParams(t, beforeRequest, at)); !errors.Is(err, ErrBillingRefundPendingUsage) {
		t.Fatalf("confirmed quote allowed while usage unsettled = %v", err)
	}
	if _, err := f.s.SettleBilling(f.ctx, requestID, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	quote := f.refundQuote(t, sub.ID, at.Add(time.Minute))
	if quote.AmountUSD != "4.000000000000" || quote.PeriodCount != 2 || len(quote.Periods) != 1 || quote.Periods[0].FirstPeriodNumber != 2 ||
		quote.ExpiresAt == nil || !quote.ExpiresAt.Equal(f.now.Add(24*time.Hour)) {
		t.Fatalf("only future cycles are refundable = %+v", quote)
	}
	params := f.refundParams(t, quote, at.Add(time.Minute))
	result, err := f.s.RefundBillingSubscription(f.ctx, params)
	if err != nil || !result.Subscription.Enabled || !result.Subscription.CanRenew || result.Subscription.PeriodCount != 1 ||
		result.Subscription.RemainingUSD != "9.000000000000" || result.BalanceUSD != "8.000000000000" {
		t.Fatalf("keep active cycle = %+v, %v", result, err)
	}
	if _, err := f.s.QuoteBillingSubscriptionRefund(f.ctx, f.actor.ID, sub.ID, at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("quote exposed another user's subscription: %v", err)
	}
}

func TestBillingRefundKnownRenewalWithMissingHistoricalPricePostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "10")
	p := f.plan(t, BillingTierDay, 1)
	bought, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, p, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_subscription_entitlements
		SET purchase_operation_id=NULL,purchase_period_count=NULL,paid_unit_usd=NULL WHERE id=$1`,
		bought.Subscription.Entitlements[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RenewBillingSubscription(f.ctx, f.renewal(t, p, bought.Subscription, 1)); err != nil {
		t.Fatal(err)
	}
	quote := f.refundQuote(t, bought.Subscription.ID, f.now)
	if quote.AmountUSD != "2.000000000000" || quote.PeriodCount != 1 || quote.Periods[0].FirstPeriodNumber != 3 ||
		quote.ExpiresAt == nil || !quote.ExpiresAt.Equal(f.now.Add(48*time.Hour)) {
		t.Fatalf("known-price renewal quote = %+v", quote)
	}
	result, err := f.s.RefundBillingSubscription(f.ctx, f.refundParams(t, quote, f.now))
	if err != nil || !result.Subscription.Enabled || result.Subscription.PeriodCount != 2 {
		t.Fatalf("preserve unprovable cycles = %+v, %v", result, err)
	}
}

func TestBillingRefundRecoversSellerIncomePostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "20")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true,commission_rate=0.1 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "refund-seller", UserRoleMember)
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id)
		VALUES('8e61b5ac7203bcde','codex','available','shared',$1)`, seller.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{UseOwnQuota: new(false),
		BillingWriteParams: billingIntegrationWrite(t, seller.ID, "seller plan to refund", f.now),
		Name:               "Member plan", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "10", Active: true,
		ModelIDs: []string{"billing-priced-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err = f.s.SubmitSellerPlan(f.ctx, PlanReviewWriteParams{PlanID: plan.ID, Version: plan.Version, ActorUserID: seller.ID, At: f.now})
	if err != nil {
		t.Fatal(err)
	}
	plan, err = f.s.ReviewSellerPlan(f.ctx, ReviewSellerPlanParams{Approve: true, PlanReviewWriteParams: PlanReviewWriteParams{
		PlanID: plan.ID, Version: plan.Version, ActorUserID: f.actor.ID, At: f.now,
	}})
	if err != nil {
		t.Fatal(err)
	}
	bought, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan.BillingPlan, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdjustUserBalance(f.ctx, AdjustUserBalanceParams{BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "seller used proceeds", f.now),
		UserID: seller.ID, USDAmount: "-3.6"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=false,commission_rate=0.7 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(24 * time.Hour * 35 / 100)
	quote := f.refundQuote(t, bought.Subscription.ID, at)
	result, err := f.s.RefundBillingSubscription(f.ctx, f.refundParams(t, quote, at))
	if err != nil || result.AmountUSD != "3.200000000000" {
		t.Fatalf("buyer refund = %+v, %v", result, err)
	}
	var balance, clawback, available string
	err = f.s.db.QueryRowContext(f.ctx, `SELECT a.balance_usd::text, r.seller_clawback_usd::text,
		(SELECT sum(c.remaining_usd)::text FROM billing_cash_credit_lots c WHERE c.user_id=a.user_id)
		FROM billing_accounts a JOIN billing_subscription_refunds r ON r.seller_user_id=a.user_id
		WHERE a.user_id=$1 AND r.subscription_id=$2`, seller.ID, bought.Subscription.ID).Scan(&balance, &clawback, &available)
	if err != nil || balance != "-3.600000000000" || clawback != "3.600000000000" || available != "0.000000000000" {
		t.Fatalf("seller clawback = %s, balance = %s, available = %s: %v", clawback, balance, available, err)
	}
	sales, err := f.s.SellerSales(f.ctx, seller.ID, 20, 0)
	if err != nil || len(sales.Sales) != 1 {
		t.Fatalf("seller sales = %+v: %v", sales, err)
	}
	sale := sales.Sales[0]
	if sale.BuyerUserID != "" || sale.RefundedPeriodCount != 2 || sale.BuyerRefundUSD != "3.200000000000" ||
		sale.SellerRefundUSD != "3.600000000000" || sale.ActualNetUSD != "0.000000000000" ||
		sales.Summary.NetUSD != "3.600000000000" || sales.Summary.ActualNetUSD != sale.ActualNetUSD {
		t.Fatalf("seller sale = %+v, summary = %+v", sale, sales.Summary)
	}
}
