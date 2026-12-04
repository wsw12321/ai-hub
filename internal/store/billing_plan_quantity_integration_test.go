//go:build integration

package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/config"
)

func TestBillingPlanCustomAmountQuantityPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	channels, err := f.s.ListBillingChannels(f.ctx)
	if err != nil || len(channels) != 1 || !channels[0].IsDefault {
		t.Fatalf("initial channels: %+v, %v", channels, err)
	}
	defaultID := channels[0].ID
	families := channels[0].Families
	families[config.ModelFamilyGPT] = BillingChannelFamily{Enabled: true, Multiplier: "0.5"}
	channel, err := f.s.CreateBillingChannel(f.ctx, BillingChannelWriteParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "configure plan channel", f.now),
		Name:               "Custom billing channel", Families: families,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertQuotedChannel := func(plan *BillingPlan) {
		t.Helper()
		if plan == nil || plan.ChannelID != channel.ID || plan.Channel == nil || plan.Channel.ID != channel.ID ||
			!equalAllocationDecimal(plan.Channel.Families[config.ModelFamilyGPT].Multiplier, "0.5") {
			t.Fatalf("wrong channel in quotation: %+v", plan)
		}
	}
	p, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "custom amount plan", f.now),
		Name:               "Ten days", Tier: BillingTierCustom, PeriodDays: 10, Active: true, ChannelID: channel.ID,
		ModelIDs:    billingIntegrationSubscriptionModels(t, f.ctx, f.s),
		AmountTiers: []BillingPlanAmountTier{{ThresholdUSD: "10", Multiplier: "1.5"}, {ThresholdUSD: "20", Multiplier: "2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertQuotedChannel(&p)
	order := f.purchase(t, p, 0, 3)
	order.Quantity, order.AmountUSD = 2, "15.00"
	f.fund(t, "45") // Enough for only one of the two subscriptions.
	var insufficient *InsufficientFundsError
	if _, err := f.s.PurchaseBillingPlan(f.ctx, order); !errors.As(err, &insufficient) {
		t.Fatalf("partial funding: %v", err)
	}
	state, err := f.s.GetBillingState(f.ctx, f.user.ID, 5, 0)
	if err != nil || len(state.Subscriptions) != 0 || !equalAllocationDecimal(state.BalanceUSD, "45") {
		t.Fatalf("partially funded order changed state: %+v, %v", state, err)
	}
	f.fund(t, "100")
	first, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	if first.Quantity != 2 || len(first.Subscriptions) != 2 || first.Subscription.ID != first.Subscriptions[0].ID ||
		first.Subscriptions[0].ID == first.Subscriptions[1].ID || !equalAllocationDecimal(first.TotalUSD, "90") ||
		!equalAllocationDecimal(first.BalanceUSD, "55") {
		t.Fatalf("multi-copy purchase: %+v", first)
	}
	if first.Subscriptions[0].PeriodID == nil || first.Subscriptions[1].PeriodID == nil ||
		*first.Subscriptions[0].PeriodID == *first.Subscriptions[1].PeriodID {
		t.Fatal("copies need separate usage periods")
	}
	assertQuotedChannel(&first.Plan)
	for _, sub := range first.Subscriptions {
		if sub.Plan == nil || sub.Plan.ChannelID != channel.ID {
			t.Fatalf("purchased subscription lost channel: %+v", sub)
		}
		if sub.PeriodCount != 3 || sub.ExpiresAt == nil || !sub.ExpiresAt.Equal(f.now.AddDate(0, 0, 30)) ||
			!equalAllocationDecimal(sub.RemainingUSD, "22.5") || len(sub.Entitlements) != 1 ||
			sub.Entitlements[0].Plan == nil || !equalAllocationDecimal(sub.Entitlements[0].Plan.PriceUSD, "15") {
			t.Fatalf("incorrect purchased entitlement: %+v", sub)
		}
		assertQuotedChannel(sub.Entitlements[0].Plan)
	}
	changed := order
	changed.Quantity = 1
	if _, err := f.s.PurchaseBillingPlan(f.ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused operation with different quantity: %v", err)
	}
	changed = order
	changed.AmountUSD = "16"
	if _, err := f.s.PurchaseBillingPlan(f.ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused operation with different amount: %v", err)
	}

	edited := f.edit(t, p)
	edited.AmountTiers = []BillingPlanAmountTier{{ThresholdUSD: "10", Multiplier: "3"}}
	updated, err := f.s.UpdateBillingPlan(f.ctx, edited)
	if err != nil || updated.Version != p.Version+1 {
		t.Fatalf("edit tiers: %+v, %v", updated, err)
	}
	assertQuotedChannel(&updated)
	renew := f.renewal(t, p, first.Subscriptions[1], 2)
	renew.AmountUSD = "20"
	if _, err := f.s.RenewBillingSubscription(f.ctx, renew); !errors.Is(err, ErrBillingPlanChanged) {
		t.Fatalf("stale tier quote: %v", err)
	}
	renew.PlanVersion = updated.Version
	extended, err := f.s.RenewBillingSubscription(f.ctx, renew)
	if err != nil {
		t.Fatal(err)
	}
	sub := extended.Subscription
	if sub.ID != first.Subscriptions[1].ID || extended.Quantity != 1 || len(sub.Entitlements) != 2 ||
		!equalAllocationDecimal(sub.RemainingUSD, "22.5") || !equalAllocationDecimal(sub.Entitlements[1].AllowanceUSD, "60") ||
		!sub.ExpiresAt.Equal(f.now.Add(50*24*time.Hour)) || !equalAllocationDecimal(extended.TotalUSD, "40") {
		t.Fatalf("renewal should append only the new tier entitlement: %+v", extended)
	}
	assertQuotedChannel(&extended.Plan)
	for _, entitlement := range sub.Entitlements {
		assertQuotedChannel(entitlement.Plan)
	}

	// Rebinding changes the live plan for both subscriptions. Their purchased
	// segments and both operation receipts keep the channel and quota sold.
	rebind := f.edit(t, updated)
	rebind.ChannelID, rebind.AmountTiers = defaultID, updated.AmountTiers
	if _, err := f.s.UpdateBillingPlan(f.ctx, rebind); err != nil {
		t.Fatal(err)
	}
	renewedReplay, err := f.s.RenewBillingSubscription(f.ctx, renew)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, extended, renewedReplay)
	order.AmountUSD = "15"
	replay, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, first, replay)
	state, err = f.s.GetBillingState(f.ctx, f.user.ID, 5, 0)
	if err != nil || len(state.Subscriptions) != 2 || !equalAllocationDecimal(state.BalanceUSD, "15") {
		t.Fatalf("unexpected state after replay: %+v, %v", state, err)
	}
	for _, current := range state.Subscriptions {
		if current.Plan == nil || current.Plan.ID != p.ID || current.Plan.ChannelID != defaultID {
			t.Fatalf("subscription does not follow the current plan binding: %+v", current.Plan)
		}
		for _, entitlement := range current.Entitlements {
			assertQuotedChannel(entitlement.Plan)
		}
	}
}

func TestBillingPlanSingleQuantityLegacyReplayPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "10")
	plan := f.plan(t, BillingTierDay, 1)
	order := f.purchase(t, plan, 0, 1)
	result, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	// Insert the old form of the append-only receipt with the fingerprint used by
	// an older gateway, independent of the current purchase implementation.
	legacy := f.purchase(t, plan, 0, 1)
	legacyFingerprint := billingOperationFingerprint("plan_purchase", f.user.ID, f.user.ID, legacy.Reason,
		plan.ID, "", "1", "0", "1")
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO billing_operations
        (operation_id, operation_type, actor_user_id, target_user_id, reason, request_fingerprint)
        VALUES($1,'plan_purchase',$2,$2,$3,$4)`, legacy.OperationID, f.user.ID, legacy.Reason, legacyFingerprint); err != nil {
		t.Fatal(err)
	}
	var legacyEntry int64
	if err := f.s.db.QueryRowContext(f.ctx, `INSERT INTO billing_ledger_entries
        (user_id,operation_id,entry_type,reason,actor_user_id,transaction_snapshot)
        SELECT user_id,$2,entry_type,reason,actor_user_id,transaction_snapshot-'quantity'-'additional_subscriptions'
        FROM billing_ledger_entries WHERE id=$1 RETURNING id`, result.Ledger.ID, legacy.OperationID).Scan(&legacyEntry); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_operations SET result_ledger_entry_id=$2 WHERE operation_id=$1`, legacy.OperationID, legacyEntry); err != nil {
		t.Fatal(err)
	}
	order = legacy
	order.Quantity = 1
	replay, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil || replay.Quantity != 1 || len(replay.Subscriptions) != 1 || replay.Subscriptions[0].ID != result.Subscription.ID || replay.Ledger.ID != legacyEntry {
		t.Fatalf("legacy receipt replay: %+v, %v", replay, err)
	}
}

func TestBillingPlanSellerQuantityPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "12")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true,commission_rate=0.25 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id,credential_kind) VALUES ('0123456789abcdef','codex','available','shared',$1,'supplier')`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "seller plan", f.now),
		Name:               "weekly", PriceUSD: "2", Tier: BillingTierWeek, AllowanceUSD: "10",
		ModelIDs: billingIntegrationSubscriptionModels(t, f.ctx, f.s), MinPeriodCount: 1, Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := globalUsageIntegrationUser(t, f.ctx, f.s, "reviewer", UserRoleMember)
	review := PlanReviewWriteParams{PlanID: plan.ID, Version: plan.Version, ActorUserID: f.actor.ID, At: f.now}
	plan, err = f.s.SubmitSellerPlan(f.ctx, review)
	if err != nil {
		t.Fatal(err)
	}
	review.Version, review.ActorUserID = plan.Version, reviewer.ID
	plan, err = f.s.ReviewSellerPlan(f.ctx, ReviewSellerPlanParams{PlanReviewWriteParams: review, Approve: true})
	if err != nil {
		t.Fatal(err)
	}
	order := f.purchase(t, plan.BillingPlan, 0, 3)
	order.Quantity = 2
	if _, err := f.s.PurchaseBillingPlan(f.ctx, order); !errors.Is(err, ErrThirdPartyAcknowledgement) {
		t.Fatalf("sale without consent: %v", err)
	}
	order.AcknowledgeThirdParty = true
	receipt, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PurchaseBillingPlan(f.ctx, order); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM billing_subscriptions WHERE source_plan_id=$1 AND user_id=$2 AND third_party_acknowledged_at IS NOT NULL`, plan.ID, f.user.ID).Scan(&copies); err != nil || copies != 2 {
		t.Fatalf("subscriptions with consent and source: %d, %v", copies, err)
	}
	sales, err := f.s.SellerSales(f.ctx, f.actor.ID, 10, 0)
	if err != nil || len(sales.Sales) != 1 {
		t.Fatalf("seller sales: %+v, %v", sales, err)
	}
	sale := sales.Sales[0]
	if sale.PeriodCount != 3 || sale.Quantity != 2 || !equalAllocationDecimal(sale.GrossUSD, receipt.TotalUSD) ||
		!equalAllocationDecimal(sale.GrossUSD, "12") || !equalAllocationDecimal(sale.CommissionUSD, "3") || !equalAllocationDecimal(sale.NetUSD, "9") {
		t.Fatalf("seller split: %+v", sale)
	}
}

func TestBillingPlanQuantityReceiptRetentionPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "4")
	plan := f.plan(t, BillingTierWeek, 1)
	order := f.purchase(t, plan, 0, 1)
	order.Quantity = 2
	sale, err := f.s.PurchaseBillingPlan(f.ctx, order)
	if err != nil {
		t.Fatal(err)
	}
	// The ledger column identifies only the first purchased period. Every
	// current period in the same order must keep its receipt available.
	for i, sub := range sale.Subscriptions {
		_, err := f.s.DeleteSubscription(f.ctx, DeleteSubscriptionParams{
			BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "disable purchased copy", f.now.Add(time.Second)),
			UserID:             f.user.ID, SubscriptionID: sub.ID, Tier: plan.Tier,
		})
		if err != nil {
			t.Fatal(err)
		}
		var eligible bool
		err = f.s.withTx(f.ctx, nil, func(tx *sql.Tx) error {
			if err := prepareInformationCandidates(f.ctx, tx, f.now.AddDate(0, 0, 1), 500); err != nil {
				return err
			}
			return tx.QueryRowContext(f.ctx, `SELECT EXISTS (SELECT 1 FROM info_ledger WHERE id=$1)`, sale.Ledger.ID).Scan(&eligible)
		})
		if err != nil || eligible != (i == len(sale.Subscriptions)-1) {
			t.Fatalf("disabled %d copies, eligible for cleanup=%t, err=%v", i+1, eligible, err)
		}
	}
}
