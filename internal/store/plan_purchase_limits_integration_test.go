//go:build integration

package store

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func planPurchaseCatalogEntry(t *testing.T, f *billingPlanFixture, id string) BillingPlan {
	t.Helper()
	plans, err := f.s.ListBillingPlans(f.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, plan := range plans {
		if plan.ID == id {
			return plan
		}
	}
	t.Fatalf("plan %s missing from the catalog", id)
	return BillingPlan{}
}

func assertPlanPurchases(t *testing.T, plan BillingPlan, limit int, purchased int64, remaining int64) {
	t.Helper()
	if plan.PurchaseLimit != limit || plan.PurchasedCount != purchased || plan.PurchasesCountedSince == nil {
		t.Fatalf("plan purchases = limit %d, purchased %d, since %v; want %d, %d", plan.PurchaseLimit, plan.PurchasedCount, plan.PurchasesCountedSince, limit, purchased)
	}
	if limit == 0 {
		if plan.PurchasesRemaining != nil {
			t.Fatalf("unlimited plan reports %d remaining", *plan.PurchasesRemaining)
		}
		return
	}
	if plan.PurchasesRemaining == nil || *plan.PurchasesRemaining != remaining {
		t.Fatalf("remaining = %v, want %d", plan.PurchasesRemaining, remaining)
	}
}

func TestPlanPurchaseLimitsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "1000")
	limit := 3
	plan, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{ModelIDs: billingIntegrationSubscriptionModels(t, f.ctx, f.s),
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "limited plan", f.now),
		Name:               "Limited", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "10", MinPeriodCount: 1, Active: true, PurchaseLimit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, plan, 3, 0, 3)
	unlimited := f.plan(t, BillingTierWeek, 1)
	if unlimited.PurchaseLimit != 0 || unlimited.PurchasesRemaining != nil {
		t.Fatalf("a plan without a limit is limited: %+v", unlimited)
	}
	balance := func() string {
		t.Helper()
		var value string
		if err := f.s.db.QueryRowContext(f.ctx, `SELECT balance_usd::text FROM billing_accounts WHERE user_id=$1`, f.user.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	subscriptions := func() int {
		t.Helper()
		var count int
		if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM billing_subscriptions WHERE user_id=$1`, f.user.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	buy := func(p BillingPlan, quantity int) (PurchaseBillingPlanParams, BillingPlanTransaction, error) {
		t.Helper()
		params := f.purchase(t, p, 0, 1)
		params.Quantity = quantity
		result, err := f.s.PurchaseBillingPlan(f.ctx, params)
		return params, result, err
	}

	// Each subscription counts once; a replay counts nothing again.
	params, first, err := buy(plan, 2)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, first.Plan, 3, 2, 1)
	replay, err := f.s.PurchaseBillingPlan(f.ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, first, replay)
	assertPlanPurchases(t, planPurchaseCatalogEntry(t, f, plan.ID), 3, 2, 1)

	// More than what is left is refused whole, before any money moves.
	before, held := balance(), subscriptions()
	if _, _, err := buy(plan, 2); !errors.Is(err, ErrPlanSoldOut) {
		t.Fatalf("over-limit purchase: %v", err)
	}
	if balance() != before || subscriptions() != held {
		t.Fatal("a refused purchase changed the balance or subscriptions")
	}
	if _, last, err := buy(plan, 1); err != nil {
		t.Fatal(err)
	} else {
		assertPlanPurchases(t, last.Plan, 3, 3, 0)
	}
	if _, _, err := buy(plan, 1); !errors.Is(err, ErrPlanSoldOut) {
		t.Fatalf("sold-out purchase: %v", err)
	}

	// Renewals never count and stay open on a sold-out plan.
	if _, err := f.s.RenewBillingSubscription(f.ctx, f.renewal(t, plan, first.Subscription, 1)); err != nil {
		t.Fatalf("renewal of a sold-out plan: %v", err)
	}
	assertPlanPurchases(t, planPurchaseCatalogEntry(t, f, plan.ID), 3, 3, 0)

	// An edit without a limit keeps it. A limit-only edit keeps the version,
	// so a buyer's confirmed quote stays valid.
	kept, err := f.s.UpdateBillingPlan(f.ctx, f.edit(t, plan))
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, kept, 3, 3, 0)
	raised := 5
	edit := f.edit(t, kept)
	edit.PurchaseLimit = &raised
	updated, err := f.s.UpdateBillingPlan(f.ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != plan.Version {
		t.Fatalf("a limit-only edit changed the version: %d -> %d", plan.Version, updated.Version)
	}
	assertPlanPurchases(t, updated, 5, 3, 2)
	if _, _, err := buy(updated, 2); err != nil {
		t.Fatalf("purchase after raising the limit: %v", err)
	}
	for _, bad := range []int{-1, MaxPlanPurchaseLimit + 1} {
		edit := f.edit(t, updated)
		edit.PurchaseLimit = &bad
		if _, err := f.s.UpdateBillingPlan(f.ctx, edit); !errors.Is(err, ErrInvalid) {
			t.Fatalf("limit %d: %v", bad, err)
		}
	}

	// Only the plan's merchant resets the count: an official plan is reset
	// without a seller, and a seller never reaches it.
	reset := func(seller string) (PlanPurchaseCounter, error) {
		return f.s.ResetPlanPurchases(f.ctx, ResetPlanPurchasesParams{
			BillingWriteParams: BillingWriteParams{ActorUserID: firstNonEmpty(seller, f.actor.ID), At: f.now.Add(time.Minute)},
			PlanID:             plan.ID, SellerUserID: seller})
	}
	if _, err := reset(f.user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("seller reset of an official plan: %v", err)
	}
	counter, err := reset("")
	if err != nil {
		t.Fatal(err)
	}
	if counter.PurchaseLimit != 5 || counter.PurchasedCount != 0 || counter.PurchasesRemaining == nil || *counter.PurchasesRemaining != 5 ||
		counter.PurchasesCountedSince == nil || !counter.PurchasesCountedSince.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("reset counter: %+v", counter)
	}
	var previous string
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT metadata->>'previous_purchased_count' FROM audit_events
		WHERE event_type='billing.plan_purchases_reset' AND subject_id=$1`, plan.ID).Scan(&previous); err != nil || previous != "5" {
		t.Fatalf("reset audit: %q %v", previous, err)
	}
	assertPlanPurchases(t, planPurchaseCatalogEntry(t, f, plan.ID), 5, 0, 5)

	// A reset never touches another plan, and a limit of 0 lifts the limit.
	if _, _, err := buy(unlimited, 4); err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, planPurchaseCatalogEntry(t, f, unlimited.ID), 0, 4, 0)
	none := 0
	edit = f.edit(t, planPurchaseCatalogEntry(t, f, plan.ID))
	edit.PurchaseLimit = &none
	lifted, err := f.s.UpdateBillingPlan(f.ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, lifted, 0, 0, 0)
	if _, err := f.s.ResetPlanPurchases(f.ctx, ResetPlanPurchasesParams{BillingWriteParams: BillingWriteParams{ActorUserID: f.actor.ID},
		PlanID: "not-a-plan"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reset of an invalid plan: %v", err)
	}
}

// Buyers racing for the last subscriptions of a plan: exactly the limit is
// sold, the rest are refused, and nobody deadlocks on the plan lock.
func TestPlanPurchaseLimitConcurrentBuyersPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	limit := 5
	plan, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{ModelIDs: billingIntegrationSubscriptionModels(t, f.ctx, f.s),
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "limited plan", f.now),
		Name:               "Race", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "10", MinPeriodCount: 1, Active: true, PurchaseLimit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	const buyers = 12
	users := make([]User, buyers)
	for i := range users {
		users[i] = globalUsageIntegrationUser(t, f.ctx, f.s, fmt.Sprintf("plan-race-%d", i), UserRoleMember)
		if _, err := f.s.AdjustUserBalance(f.ctx, AdjustUserBalanceParams{BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "fund", f.now),
			UserID: users[i].ID, USDAmount: "10"}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, buyers)
	start := make(chan struct{})
	for i, user := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = f.s.PurchaseBillingPlan(f.ctx, PurchaseBillingPlanParams{BillingWriteParams: billingIntegrationWrite(t, user.ID, "race", f.now),
				UserID: user.ID, PlanID: plan.ID, PlanVersion: plan.Version, PeriodCount: 1})
		}()
	}
	close(start)
	wg.Wait()
	sold, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			sold++
		case errors.Is(err, ErrPlanSoldOut):
			refused++
		default:
			t.Fatalf("unexpected purchase error: %v", err)
		}
	}
	if sold != limit || refused != buyers-limit {
		t.Fatalf("sold %d, refused %d", sold, refused)
	}
	var bought int
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT count(*) FROM billing_subscriptions WHERE source_plan_id=$1`, plan.ID).Scan(&bought); err != nil || bought != limit {
		t.Fatalf("subscriptions bought: %d %v", bought, err)
	}
	assertPlanPurchases(t, planPurchaseCatalogEntry(t, f, plan.ID), limit, int64(limit), 0)
}

func TestSellerPlanPurchaseLimitPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true, max_plans_per_user=5 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "limit-seller", UserRoleMember)
	other := globalUsageIntegrationUser(t, f.ctx, f.s, "limit-other-seller", UserRoleMember)
	limit := 2
	created, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{BillingWriteParams: billingIntegrationWrite(t, seller.ID, "publish", f.now),
		Name: "Seller limited", PriceUSD: "1", Tier: BillingTierDay, AllowanceUSD: "5", ModelIDs: billingIntegrationSubscriptionModels(t, f.ctx, f.s),
		MinPeriodCount: 1, Active: true, PurchaseLimit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	assertPlanPurchases(t, created.BillingPlan, 2, 0, 2)
	submitted, err := f.s.SubmitSellerPlan(f.ctx, PlanReviewWriteParams{PlanID: created.ID, Version: created.Version, ActorUserID: seller.ID, At: f.now})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := f.s.ReviewSellerPlan(f.ctx, ReviewSellerPlanParams{PlanReviewWriteParams: PlanReviewWriteParams{
		PlanID: submitted.ID, Version: submitted.Version, ActorUserID: f.actor.ID, At: f.now}, Approve: true})
	if err != nil {
		t.Fatal(err)
	}

	// Changing only the limit neither returns the plan to review nor changes
	// its version; listing it again keeps the limit.
	raised := 4
	updated, err := f.s.UpdateSellerPlan(f.ctx, SellerPlanParams{BillingWriteParams: billingIntegrationWrite(t, seller.ID, "limit", f.now),
		PlanID: approved.ID, Version: approved.Version, Name: approved.Name, Description: approved.Description, PriceUSD: approved.PriceUSD,
		Tier: approved.Tier, PeriodDays: approved.PeriodDays, AllowanceUSD: approved.AllowanceUSD, ModelIDs: approved.ModelIDs,
		MinPeriodCount: approved.MinPeriodCount, Active: approved.Active, PurchaseLimit: &raised})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ReviewStatus != PlanReviewApproved || updated.Version != approved.Version {
		t.Fatalf("limit edit: status %s version %d -> %d", updated.ReviewStatus, approved.Version, updated.Version)
	}
	assertPlanPurchases(t, updated.BillingPlan, 4, 0, 4)
	delisted, err := f.s.SetSellerPlanListing(f.ctx, SetSellerPlanListingParams{BillingWriteParams: billingIntegrationWrite(t, seller.ID, "delist", f.now),
		PlanID: updated.ID, Version: updated.Version, Active: false})
	if err != nil || delisted.PurchaseLimit != 4 {
		t.Fatalf("listing change lost the limit: %+v %v", delisted.BillingPlan, err)
	}

	// Buyers see the limit and what is left, never the count.
	if _, err := f.s.SetSellerPlanListing(f.ctx, SetSellerPlanListingParams{BillingWriteParams: billingIntegrationWrite(t, seller.ID, "list", f.now),
		PlanID: delisted.ID, Version: delisted.Version, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_plan_purchase_limits SET purchased_count=3 WHERE plan_id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	market, err := f.s.MarketPlans(f.ctx, f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, plan := range market {
		if plan.ID == created.ID {
			found = true
			if plan.PurchaseLimit != 4 || plan.PurchasedCount != 0 || plan.PurchasesCountedSince != nil || plan.PurchasesRemaining == nil || *plan.PurchasesRemaining != 1 {
				t.Fatalf("market view: %+v", plan.BillingPlan)
			}
		}
	}
	if !found {
		t.Fatal("seller plan missing from the market")
	}

	// Only its seller resets it; the Owner's official route and other sellers
	// do not reach it.
	for _, actor := range []struct{ id, seller string }{{other.ID, other.ID}, {f.actor.ID, ""}} {
		if _, err := f.s.ResetPlanPurchases(f.ctx, ResetPlanPurchasesParams{BillingWriteParams: BillingWriteParams{ActorUserID: actor.id},
			PlanID: created.ID, SellerUserID: actor.seller}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("reset by %s: %v", actor.id, err)
		}
	}
	counter, err := f.s.ResetPlanPurchases(f.ctx, ResetPlanPurchasesParams{BillingWriteParams: BillingWriteParams{ActorUserID: seller.ID},
		PlanID: created.ID, SellerUserID: seller.ID})
	if err != nil || counter.PurchasedCount != 0 || counter.PurchaseLimit != 4 {
		t.Fatalf("seller reset: %+v %v", counter, err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=false WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ResetPlanPurchases(f.ctx, ResetPlanPurchasesParams{BillingWriteParams: BillingWriteParams{ActorUserID: seller.ID},
		PlanID: created.ID, SellerUserID: seller.ID}); !errors.Is(err, ErrMarketplaceDisabled) {
		t.Fatalf("reset with the marketplace off: %v", err)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
