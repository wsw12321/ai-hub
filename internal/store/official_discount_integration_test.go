//go:build integration

package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func officialDiscountTestPlan(t *testing.T, f *billingPlanFixture, price string) BillingPlan {
	t.Helper()
	plan, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{ModelIDs: billingIntegrationSubscriptionModels(t, f.ctx, f.s),
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "discount test plan", f.now),
		Name:               "Discount plan " + price, Tier: BillingTierDay, PriceUSD: price, AllowanceUSD: "10", MinPeriodCount: 1, Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// setTestOfficialDiscount writes a new setting on top of the current revision.
func setTestOfficialDiscount(t *testing.T, f *billingPlanFixture, enabled bool, ratio string) OfficialDiscount {
	t.Helper()
	current, err := f.s.OfficialDiscount(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	discount, err := f.s.SetOfficialDiscount(f.ctx, OfficialDiscountWriteParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "set official discount", f.now),
		Enabled:            enabled, Ratio: ratio, Revision: current.Revision,
	})
	if err != nil || discount.Revision != current.Revision+1 {
		t.Fatalf("set official discount: %+v, %v", discount, err)
	}
	return discount
}

func officialDiscountTestBalance(t *testing.T, f *billingPlanFixture, userID string) string {
	t.Helper()
	var balance string
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT balance_usd::text FROM billing_accounts WHERE user_id=$1`, userID).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	return balance
}

func officialDiscountTestSchema(t *testing.T, ctx context.Context, s *Store) string {
	t.Helper()
	var schema string
	if err := s.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestOfficialDiscountMigrationSeedsDisabledSettingPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newInformationIntegrationStore(t, ctx)
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var upgrade Migration
	for _, migration := range migrations {
		if migration.Name == "0061_official_discount.sql" {
			upgrade = migration
			break
		}
		if _, err := s.db.ExecContext(ctx, migration.SQL); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if upgrade.SQL == "" {
		t.Fatal("official discount migration missing")
	}
	if _, err := s.OfficialDiscount(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("discount before migration: %v", err)
	}
	promotions, err := s.BillingPromotions(ctx)
	if err != nil || promotions.OfficialDiscount != nil || promotions.DefaultChannel == nil || !promotions.DefaultChannel.IsDefault {
		t.Fatalf("promotions before migration = %+v, %v", promotions, err)
	}

	// A search path that reaches another schema's discount table never reads
	// it as this schema's setting.
	other := informationIntegrationStore(t, ctx)
	if _, err := other.db.ExecContext(ctx, `UPDATE official_discount_settings SET enabled=true,ratio=0.5`); err != nil {
		t.Fatal(err)
	}
	configuration, err := pgx.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	configuration.RuntimeParams["search_path"] = officialDiscountTestSchema(t, ctx, s) + "," + officialDiscountTestSchema(t, ctx, other)
	shadowed := New(stdlib.OpenDB(*configuration))
	defer shadowed.Close()
	if _, err := shadowed.OfficialDiscount(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign schema discount read: %v", err)
	}
	if promotions, err := shadowed.BillingPromotions(ctx); err != nil || promotions.OfficialDiscount != nil {
		t.Fatalf("foreign schema promotions = %+v, %v", promotions, err)
	}

	if _, err := s.db.ExecContext(ctx, upgrade.SQL); err != nil {
		t.Fatal(err)
	}
	discount, err := s.OfficialDiscount(ctx)
	if err != nil || discount.Enabled || discount.Ratio != "1" || discount.Revision != 1 || discount.Active() || discount.EffectiveRatio() != "1" {
		t.Fatalf("default discount = %+v, %v", discount, err)
	}
	if promotions, err := s.BillingPromotions(ctx); err != nil || promotions.OfficialDiscount == nil || *promotions.OfficialDiscount != discount || promotions.DefaultChannel == nil {
		t.Fatalf("promotions after migration = %+v, %v", promotions, err)
	}
	for _, statement := range []string{
		`UPDATE official_discount_settings SET ratio=0`,
		`UPDATE official_discount_settings SET ratio=-0.5`,
		`UPDATE official_discount_settings SET ratio=1.000001`,
		`UPDATE official_discount_settings SET ratio=0.1234567`,
		`UPDATE official_discount_settings SET revision=0`,
		`INSERT INTO official_discount_settings(singleton) VALUES (false)`,
		`INSERT INTO official_discount_settings(singleton) VALUES (true)`,
	} {
		if _, err := s.db.ExecContext(ctx, statement); err == nil {
			t.Fatalf("constraint accepted %s", statement)
		}
	}
}

func TestOfficialDiscountWritesReplayAndConflictsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	s, ctx := f.s, f.ctx
	initial, err := s.OfficialDiscount(ctx)
	if err != nil || initial.Enabled || initial.Ratio != "1" || initial.Revision != 1 {
		t.Fatalf("initial discount = %+v, %v", initial, err)
	}
	write := OfficialDiscountWriteParams{BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "spring promotion", f.now),
		Enabled: true, Ratio: "0.80", Revision: 1}
	changed, err := s.SetOfficialDiscount(ctx, write)
	if err != nil || !changed.Enabled || changed.Ratio != "0.8" || changed.Revision != 2 || !changed.UpdatedAt.Equal(f.now) ||
		!changed.Active() || changed.EffectiveRatio() != "0.8" {
		t.Fatalf("enable discount = %+v, %v", changed, err)
	}
	replayed, err := s.SetOfficialDiscount(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, changed, replayed)

	mismatch := write
	mismatch.Ratio = "0.7"
	if _, err := s.SetOfficialDiscount(ctx, mismatch); !errors.Is(err, ErrConflict) || errors.Is(err, ErrBillingOperationCleaned) {
		t.Fatalf("operation reuse with a new payload: %v", err)
	}
	stale := write
	stale.BillingWriteParams = billingIntegrationWrite(t, f.actor.ID, "stale tab", f.now)
	if _, err := s.SetOfficialDiscount(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	for _, invalid := range []OfficialDiscountWriteParams{
		{Enabled: true, Ratio: "0", Revision: 2}, {Enabled: true, Ratio: "1.5", Revision: 2},
		{Enabled: true, Ratio: "0.1234567", Revision: 2}, {Enabled: true, Ratio: "", Revision: 2},
		{Enabled: true, Ratio: "0.5", Revision: 0},
	} {
		invalid.BillingWriteParams = billingIntegrationWrite(t, f.actor.ID, "invalid discount", f.now)
		if _, err := s.SetOfficialDiscount(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid discount %+v: %v", invalid, err)
		}
	}
	cleaned := write
	cleaned.BillingWriteParams = billingIntegrationWrite(t, f.actor.ID, "cleaned operation", f.now)
	cleaned.Revision = 2
	if _, err := s.db.ExecContext(ctx, `INSERT INTO billing_operation_tombstones(operation_id) VALUES ($1)`, cleaned.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetOfficialDiscount(ctx, cleaned); !errors.Is(err, ErrBillingOperationCleaned) {
		t.Fatalf("cleaned operation: %v", err)
	}

	var userID sql.NullString
	var snapshot []byte
	var entries int
	if err := s.db.QueryRowContext(ctx, `SELECT user_id, transaction_snapshot, count(*) OVER ()
		FROM billing_ledger_entries WHERE operation_id=$1 AND entry_type='official_discount'`, write.OperationID).Scan(&userID, &snapshot, &entries); err != nil {
		t.Fatal(err)
	}
	var recorded OfficialDiscount
	if err := json.Unmarshal(snapshot, &recorded); err != nil || userID.Valid || entries != 1 || !recorded.UpdatedAt.Equal(changed.UpdatedAt) ||
		recorded.Enabled != changed.Enabled || recorded.Ratio != changed.Ratio || recorded.Revision != changed.Revision {
		t.Fatalf("ledger entry user=%v entries=%d snapshot=%s err=%v", userID, entries, snapshot, err)
	}
	var subjectType, subjectID string
	var metadata []byte
	var events int
	if err := s.db.QueryRowContext(ctx, `SELECT subject_type, subject_id, metadata, count(*) OVER () FROM audit_events
		WHERE event_type='billing.official_discount_updated' AND metadata->>'operation_id'=$1`, write.OperationID).Scan(&subjectType, &subjectID, &metadata, &events); err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Previous, Current struct {
			Enabled  bool
			Ratio    string
			Revision int64
		}
	}
	if err := json.Unmarshal(metadata, &audit); err != nil || subjectType != "billing_settings" || subjectID != "official_discount" || events != 1 ||
		audit.Previous.Enabled || audit.Previous.Ratio != "1" || audit.Previous.Revision != 1 ||
		!audit.Current.Enabled || audit.Current.Ratio != "0.8" || audit.Current.Revision != 2 {
		t.Fatalf("audit %s/%s events=%d metadata=%s err=%v", subjectType, subjectID, events, metadata, err)
	}

	promotions, err := s.BillingPromotions(ctx)
	if err != nil || promotions.OfficialDiscount == nil || promotions.OfficialDiscount.Ratio != "0.8" || promotions.OfficialDiscount.Revision != 2 ||
		promotions.DefaultChannel == nil || !promotions.DefaultChannel.IsDefault {
		t.Fatalf("promotions = %+v, %v", promotions, err)
	}
	disabled := setTestOfficialDiscount(t, f, false, "0.8")
	if disabled.Enabled || disabled.Ratio != "0.8" || disabled.Revision != 3 || disabled.Active() || disabled.EffectiveRatio() != "1" {
		t.Fatalf("disabled discount = %+v", disabled)
	}
	full := setTestOfficialDiscount(t, f, true, "1.000000")
	if full.Ratio != "1" || full.Active() || full.EffectiveRatio() != "1" {
		t.Fatalf("full-price discount = %+v", full)
	}
}

func TestOfficialDiscountChargesOfficialPurchasesAndRenewalsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	s, ctx := f.s, f.ctx
	f.fund(t, "100")
	plan := officialDiscountTestPlan(t, f, "2")

	// An inactive discount charges list price and refuses a stale discounted quote.
	staleQuote := f.purchase(t, plan, 0, 1)
	staleQuote.DiscountRatio = "0.8"
	if _, err := s.PurchaseBillingPlan(ctx, staleQuote); !errors.Is(err, ErrOfficialDiscountChanged) || !errors.Is(err, ErrBillingPlanChanged) {
		t.Fatalf("stale discounted quote: %v", err)
	}

	discount := setTestOfficialDiscount(t, f, true, "0.850")
	for _, ratio := range []string{"", "1", "0.8", "0.850001"} {
		quote := f.purchase(t, plan, 0, 3)
		quote.DiscountRatio = ratio
		if _, err := s.PurchaseBillingPlan(ctx, quote); !errors.Is(err, ErrOfficialDiscountChanged) {
			t.Fatalf("purchase confirmed at %q: %v", ratio, err)
		}
	}
	invalid := f.purchase(t, plan, 0, 3)
	invalid.DiscountRatio = "0"
	if _, err := s.PurchaseBillingPlan(ctx, invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid confirmed ratio: %v", err)
	}
	if balance := officialDiscountTestBalance(t, f, f.user.ID); balance != "100.000000000000" {
		t.Fatalf("refused purchases charged the buyer: %s", balance)
	}

	buy := f.purchase(t, plan, 0, 3)
	buy.DiscountRatio = "0.850"
	bought, err := s.PurchaseBillingPlan(ctx, buy)
	wantPurchase := PlanDiscountApplied{Ratio: "0.85", Revision: discount.Revision, UnitPriceUSD: "1.700000000000", ListTotalUSD: "6.000000000000"}
	if err != nil || bought.TotalUSD != "5.100000000000" || bought.BalanceUSD != "94.900000000000" || bought.Discount == nil || *bought.Discount != wantPurchase ||
		bought.Plan.PriceUSD != "2.000000000000" || bought.Ledger.AmountUSD != "5.100000000000" || bought.Ledger.CashDeltaUSD != "-5.100000000000" {
		t.Fatalf("discounted purchase = %+v, %v", bought, err)
	}
	assertOfficialDiscountRecord(t, f, bought, buy.OperationID, "billing.plan_purchase", wantPurchase)

	// The committed result survives a later discount change.
	renewalDiscount := setTestOfficialDiscount(t, f, true, "0.5")
	replayed, err := s.PurchaseBillingPlan(ctx, buy)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, bought, replayed)

	renew := f.renewal(t, plan, bought.Subscription, 2)
	renew.DiscountRatio = "0.85"
	if _, err := s.RenewBillingSubscription(ctx, renew); !errors.Is(err, ErrOfficialDiscountChanged) {
		t.Fatalf("renewal at the old ratio: %v", err)
	}
	renew.OperationID = billingIntegrationWrite(t, f.user.ID, "renew plan", f.now).OperationID
	renew.DiscountRatio = "0.5"
	renewed, err := s.RenewBillingSubscription(ctx, renew)
	wantRenewal := PlanDiscountApplied{Ratio: "0.5", Revision: renewalDiscount.Revision, UnitPriceUSD: "1.000000000000", ListTotalUSD: "4.000000000000"}
	if err != nil || renewed.TotalUSD != "2.000000000000" || renewed.BalanceUSD != "92.900000000000" || renewed.Discount == nil || *renewed.Discount != wantRenewal ||
		renewed.Ledger.EntryType != "plan_renewal" || renewed.Ledger.AmountUSD != "2.000000000000" || renewed.Subscription.PeriodCount != 5 {
		t.Fatalf("discounted renewal = %+v, %v", renewed, err)
	}
	assertOfficialDiscountRecord(t, f, renewed, renew.OperationID, "billing.plan_renewal", wantRenewal)
	renewReplay, err := s.RenewBillingSubscription(ctx, renew)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, renewed, renewReplay)

	// While the discount is off, editing its ratio does not disturb buyers
	// who confirmed list price.
	setTestOfficialDiscount(t, f, false, "0.7")
	for _, ratio := range []string{"", "1"} {
		quote := f.purchase(t, plan, 0, 1)
		quote.DiscountRatio = ratio
		listPrice, err := s.PurchaseBillingPlan(ctx, quote)
		if err != nil || listPrice.TotalUSD != "2.000000000000" || listPrice.Discount != nil || bytes.Contains(listPrice.Ledger.TransactionSnapshot, []byte(`"discount"`)) {
			t.Fatalf("list price purchase at %q = %+v, %v", ratio, listPrice, err)
		}
	}
	disabledQuote := f.purchase(t, plan, 0, 1)
	disabledQuote.DiscountRatio = "0.7"
	if _, err := s.PurchaseBillingPlan(ctx, disabledQuote); !errors.Is(err, ErrOfficialDiscountChanged) {
		t.Fatalf("disabled discount quote: %v", err)
	}
	setTestOfficialDiscount(t, f, false, "0.6")
	if listPrice, err := s.PurchaseBillingPlan(ctx, f.purchase(t, plan, 0, 1)); err != nil || listPrice.TotalUSD != "2.000000000000" || listPrice.BalanceUSD != "86.900000000000" {
		t.Fatalf("purchase after a disabled ratio edit = %+v, %v", listPrice, err)
	}
}

// The discount lowers what every copy pays for every period, including a
// custom amount; the quota still follows the amount the buyer chose.
func TestOfficialDiscountCoversCopiesAndCustomAmountsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	s, ctx := f.s, f.ctx
	f.fund(t, "100")
	fixed := officialDiscountTestPlan(t, f, "2")
	custom, err := s.CreateBillingPlan(ctx, CreateBillingPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "custom discount plan", f.now),
		Name:               "Custom discount", Tier: BillingTierCustom, PeriodDays: 10, Active: true,
		ModelIDs:    billingIntegrationSubscriptionModels(t, ctx, s),
		AmountTiers: []BillingPlanAmountTier{{ThresholdUSD: "10", Multiplier: "1.5"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	discount := setTestOfficialDiscount(t, f, true, "0.8")

	buy := f.purchase(t, fixed, 0, 3)
	buy.Quantity, buy.DiscountRatio = 2, "0.8"
	bought, err := s.PurchaseBillingPlan(ctx, buy)
	want := PlanDiscountApplied{Ratio: "0.8", Revision: discount.Revision, UnitPriceUSD: "1.600000000000", ListTotalUSD: "12.000000000000"}
	if err != nil || bought.Quantity != 2 || len(bought.Subscriptions) != 2 || bought.TotalUSD != "9.600000000000" ||
		bought.BalanceUSD != "90.400000000000" || bought.Discount == nil || *bought.Discount != want {
		t.Fatalf("discounted multi-copy purchase = %+v, %v", bought, err)
	}
	for _, sub := range bought.Subscriptions {
		if !equalAllocationDecimal(sub.RemainingUSD, "10") || sub.PeriodCount != 3 {
			t.Fatalf("discount changed the purchased quota: %+v", sub)
		}
	}
	assertOfficialDiscountRecord(t, f, bought, buy.OperationID, "billing.plan_purchase", want)
	replayed, err := s.PurchaseBillingPlan(ctx, buy)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, bought, replayed)
	unconfirmed := buy
	unconfirmed.DiscountRatio = ""
	if _, err := s.PurchaseBillingPlan(ctx, unconfirmed); !errors.Is(err, ErrConflict) || errors.Is(err, ErrBillingPlanChanged) {
		t.Fatalf("reused operation without the confirmed ratio: %v", err)
	}

	order := f.purchase(t, custom, 0, 3)
	order.Quantity, order.AmountUSD, order.DiscountRatio = 2, "15.5", "0.8"
	customBought, err := s.PurchaseBillingPlan(ctx, order)
	wantCustom := PlanDiscountApplied{Ratio: "0.8", Revision: discount.Revision, UnitPriceUSD: "12.400000000000", ListTotalUSD: "93.000000000000"}
	if err != nil || customBought.TotalUSD != "74.400000000000" || customBought.BalanceUSD != "16.000000000000" ||
		customBought.Discount == nil || *customBought.Discount != wantCustom ||
		!equalAllocationDecimal(customBought.Plan.PriceUSD, "15.5") || !equalAllocationDecimal(customBought.Plan.AllowanceUSD, "23.25") {
		t.Fatalf("discounted custom purchase = %+v, %v", customBought, err)
	}
	for _, sub := range customBought.Subscriptions {
		if !equalAllocationDecimal(sub.RemainingUSD, "23.25") || len(sub.Entitlements) != 1 || sub.Entitlements[0].Plan == nil ||
			!equalAllocationDecimal(sub.Entitlements[0].Plan.PriceUSD, "15.5") {
			t.Fatalf("custom entitlement records the discounted price: %+v", sub)
		}
	}
	assertOfficialDiscountRecord(t, f, customBought, order.OperationID, "billing.plan_purchase", wantCustom)

	renew := f.renewal(t, custom, customBought.Subscriptions[1], 1)
	renew.AmountUSD, renew.DiscountRatio = "10", "0.8"
	renewed, err := s.RenewBillingSubscription(ctx, renew)
	wantRenewal := PlanDiscountApplied{Ratio: "0.8", Revision: discount.Revision, UnitPriceUSD: "8.000000000000", ListTotalUSD: "10.000000000000"}
	if err != nil || renewed.TotalUSD != "8.000000000000" || renewed.BalanceUSD != "8.000000000000" || renewed.Discount == nil ||
		*renewed.Discount != wantRenewal || len(renewed.Subscription.Entitlements) != 2 ||
		!equalAllocationDecimal(renewed.Subscription.Entitlements[1].AllowanceUSD, "10") {
		t.Fatalf("discounted custom renewal = %+v, %v", renewed, err)
	}
	assertOfficialDiscountRecord(t, f, renewed, renew.OperationID, "billing.plan_renewal", wantRenewal)
}

func assertOfficialDiscountRecord(t *testing.T, f *billingPlanFixture, result BillingPlanTransaction, operationID, eventType string, want PlanDiscountApplied) {
	t.Helper()
	var snapshot billingTransactionSnapshot
	if err := json.Unmarshal(result.Ledger.TransactionSnapshot, &snapshot); err != nil || snapshot.Discount == nil || *snapshot.Discount != want ||
		snapshot.TotalUSD != result.TotalUSD {
		t.Fatalf("ledger snapshot = %s, %v", result.Ledger.TransactionSnapshot, err)
	}
	var stored struct {
		Amount   string
		Snapshot []byte
	}
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT amount_usd::text, transaction_snapshot FROM billing_ledger_entries WHERE operation_id=$1`, operationID).Scan(&stored.Amount, &stored.Snapshot); err != nil {
		t.Fatal(err)
	}
	var storedSnapshot billingTransactionSnapshot
	if err := json.Unmarshal(stored.Snapshot, &storedSnapshot); err != nil || stored.Amount != result.TotalUSD || storedSnapshot.Discount == nil || *storedSnapshot.Discount != want {
		t.Fatalf("stored ledger amount=%s snapshot=%s err=%v", stored.Amount, stored.Snapshot, err)
	}
	var metadata []byte
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT metadata FROM audit_events WHERE event_type=$1 AND metadata->>'operation_id'=$2`, eventType, operationID).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	var audit struct {
		TotalUSD string `json:"total_usd"`
		Discount struct {
			Ratio        string `json:"ratio"`
			Revision     int64  `json:"revision"`
			UnitPriceUSD string `json:"unit_price_usd"`
			ListTotalUSD string `json:"list_total_usd"`
		} `json:"discount"`
	}
	if err := json.Unmarshal(metadata, &audit); err != nil || audit.TotalUSD != result.TotalUSD ||
		PlanDiscountApplied(audit.Discount) != want {
		t.Fatalf("audit metadata = %s, %v", metadata, err)
	}
}

func TestOfficialDiscountRejectsZeroDiscountedPricePostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "1")
	plan := officialDiscountTestPlan(t, f, "0.000000000001")
	setTestOfficialDiscount(t, f, true, "0.4")
	buy := f.purchase(t, plan, 0, 1)
	buy.DiscountRatio = "0.4"
	if _, err := f.s.PurchaseBillingPlan(f.ctx, buy); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
		t.Fatalf("zero discounted price: %v", err)
	}
	setTestOfficialDiscount(t, f, true, "0.5")
	buy = f.purchase(t, plan, 0, 1)
	buy.DiscountRatio = "0.5"
	bought, err := f.s.PurchaseBillingPlan(f.ctx, buy)
	if err != nil || bought.TotalUSD != "0.000000000001" || bought.Discount == nil || bought.Discount.UnitPriceUSD != "0.000000000001" {
		t.Fatalf("half-up discounted price = %+v, %v", bought, err)
	}
}

func TestOfficialDiscountLeavesSellerPlansAtListPricePostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "10")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true, commission_rate=0.1 WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "discount-seller", UserRoleMember)
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id)
		VALUES('8e61b5ac7203bcde','codex','available','shared',$1)`, seller.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{UseOwnQuota: new(false),
		BillingWriteParams: billingIntegrationWrite(t, seller.ID, "member plan under official discount", f.now),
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
	setTestOfficialDiscount(t, f, true, "0.5")
	// A seller plan ignores the confirmed ratio and charges list price.
	for _, test := range []struct {
		ratio, balance string
		count          int
	}{{"", "6.000000000000", 2}, {"0.5", "4.000000000000", 1}, {"0.3", "2.000000000000", 1}} {
		buy := f.purchase(t, plan.BillingPlan, 0, test.count)
		buy.DiscountRatio = test.ratio
		bought, err := f.s.PurchaseBillingPlan(f.ctx, buy)
		if err != nil || bought.Discount != nil || bought.BalanceUSD != test.balance || bytes.Contains(bought.Ledger.TransactionSnapshot, []byte(`"discount"`)) {
			t.Fatalf("seller plan purchase at %q = %+v, %v", test.ratio, bought, err)
		}
	}
	rows, err := f.s.db.QueryContext(f.ctx, `SELECT gross_usd::text, net_usd::text FROM marketplace_sales WHERE buyer_user_id=$1 ORDER BY id`, f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sales []string
	for rows.Next() {
		var gross, net string
		if err := rows.Scan(&gross, &net); err != nil {
			t.Fatal(err)
		}
		sales = append(sales, gross+"/"+net)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(sales) != 3 || sales[0] != "4.000000000000/3.600000000000" || sales[1] != "2.000000000000/1.800000000000" || sales[2] != "2.000000000000/1.800000000000" {
		t.Fatalf("seller sales = %v", sales)
	}
	if balance := officialDiscountTestBalance(t, f, seller.ID); balance != "7.200000000000" {
		t.Fatalf("seller income = %s", balance)
	}
}
