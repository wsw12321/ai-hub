//go:build integration

package store

import (
	"testing"
	"time"
)

func TestBillingRefundHistoryCleanupRetainsRefundableSalesPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	now := f.now
	f.now = now.Add(-72 * time.Hour)
	f.s.now = func() time.Time { return f.now }
	f.fund(t, "20")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true,commission_rate=0.1 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "refund-cleanup-seller", UserRoleMember)
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id)
		VALUES('8e61b5ac7203bcde','codex','available','shared',$1)`, seller.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{UseOwnQuota: new(false),
		BillingWriteParams: billingIntegrationWrite(t, seller.ID, "seller plan for cleanup", f.now),
		Name:               "Seller plan", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "10", Active: true,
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
	order := f.purchase(t, plan.BillingPlan, 0, 5)
	order.Quantity = 2
	purchase, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdjustUserBalance(f.ctx, AdjustUserBalanceParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "seller spent their proceeds", f.now),
		UserID:             seller.ID, USDAmount: "-18",
	}); err != nil {
		t.Fatal(err)
	}

	// Advance both copies beyond the initial period. The ledger and its cash
	// lots are now old enough to delete, but the sale still backs live rights.
	f.now = now
	if _, err := f.s.GetBillingState(f.ctx, f.user.ID, 50, 0); err != nil {
		t.Fatal(err)
	}
	cutoff, err := InformationCutoff(f.now, 1)
	if err != nil {
		t.Fatal(err)
	}
	first := informationIntegrationDrain(t, f.ctx, f.s, f.actor.ID, cutoff)
	var saleID int64
	var ledgerLinks int
	err = f.s.db.QueryRowContext(f.ctx, `SELECT id,num_nonnulls(buyer_ledger_entry_id,seller_ledger_entry_id)
		FROM marketplace_sales WHERE operation_id=$1`, order.OperationID).Scan(&saleID, &ledgerLinks)
	if err != nil || ledgerLinks != 0 || first.Report.DeleteCounts["marketplace_sales"] != 0 ||
		first.Report.RetainedCounts["marketplace_sales"] != 1 {
		t.Fatalf("live sale after ledger cleanup = %d, links %d, report %+v, %v", saleID, ledgerLinks, first.Report, err)
	}

	// Refund the first copy from the purchase metadata retained with the
	// entitlement. The second copy still has scheduled paid periods.
	quote := f.refundQuote(t, purchase.Subscriptions[0].ID, f.now)
	result, err := f.s.RefundBillingSubscription(f.ctx, f.refundParams(t, quote, f.now))
	if err != nil || result.AmountUSD != "4.000000000000" {
		t.Fatalf("refund following ledger cleanup = %+v, %v", result, err)
	}
	var refunds int
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM billing_subscription_refunds WHERE purchase_sale_id=$1`, saleID).Scan(&refunds); err != nil || refunds != 1 {
		t.Fatalf("marketplace refund history = %d, %v", refunds, err)
	}

	// Expire the second copy and advance past the retention cutoff. The sale
	// should then be removed together with its historical refund detail.
	f.now = now.Add(7 * 24 * time.Hour)
	if _, err := f.s.GetBillingState(f.ctx, f.user.ID, 50, 0); err != nil {
		t.Fatal(err)
	}
	cutoff, err = InformationCutoff(f.now, 1)
	if err != nil {
		t.Fatal(err)
	}
	final := informationIntegrationDrain(t, f.ctx, f.s, f.actor.ID, cutoff)
	if final.Report.DeleteCounts["marketplace_sales"] != 1 || final.Report.DeleteCounts["billing_subscription_refunds"] != 1 {
		t.Fatalf("expired refund history cleanup = %+v", final.Report)
	}
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM billing_subscription_refunds WHERE purchase_sale_id=$1`, saleID).Scan(&refunds); err != nil || refunds != 0 {
		t.Fatalf("remaining refund history = %d, %v", refunds, err)
	}
}
