//go:build integration

package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestBillingChannelChargesPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "12")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_channels SET gpt_multiplier=2 WHERE is_default`); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "test channel plan", f.now),
		Name:               "Channel plan", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "4", MinPeriodCount: 1, Active: true,
		ModelIDs: []string{"billing-priced-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bought, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetModelMultiplier(f.ctx, SetModelMultiplierParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "test channel and model factors", f.now),
		Model:              "billing-priced-model", Multiplier: "2",
	}); err != nil {
		t.Fatal(err)
	}
	r := billingIntegrationReserveAndComplete(t, f.ctx, f.s, f.user, f.device, f.key, "split-channel-funding", f.now,
		5_000_000, "0.5", "billing-priced-model")
	channels, err := readTestBillingChannelSnapshot(f, r.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	original := channels[*bought.Subscription.PeriodID]
	if len(channels) != 1 || original.ID == "" || original.Name != "默认渠道" || !equalAllocationDecimal(original.Multiplier, "2") {
		t.Fatalf("captured channel = %+v", channels)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_channels SET gpt_multiplier=3 WHERE is_default`); err != nil {
		t.Fatal(err)
	}
	settled, err := f.s.SettleBilling(f.ctx, r.RequestID, f.now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	assertBillingChannelSettlement(t, settled, "7.000000000000", "7.000000000000", "0.000000000000")
	var body []byte
	var cashDelta string
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT transaction_snapshot,cash_delta_usd::text
		FROM billing_ledger_entries WHERE request_id=$1`, r.RequestID).Scan(&body, &cashDelta); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		ChannelCharges []billingChannelCharge `json:"channel_charges"`
	}
	if err := json.Unmarshal(body, &entry); err != nil {
		t.Fatal(err)
	}
	want := []billingChannelCharge{{fundingChannel: original, AmountUSD: "4.000000000000"}}
	if !reflect.DeepEqual(entry.ChannelCharges, want) || cashDelta != "-3.000000000000" {
		t.Fatalf("channel charges = %+v, cash delta = %s", entry.ChannelCharges, cashDelta)
	}
	replayed, err := f.s.SettleBilling(f.ctx, r.RequestID, f.now.Add(2*time.Second))
	if err != nil || !reflect.DeepEqual(replayed, settled) {
		t.Fatalf("settlement replay = %+v, %v", replayed, err)
	}
}

func TestBillingChannelFamilyFundingPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	billingIntegrationModelScopes(t, f.ctx, f.s, "billing-priced-model", "gemini-channel-model", "claude-channel-model")
	f.fund(t, "2")
	var channelID string
	if err := f.s.db.QueryRowContext(f.ctx, `INSERT INTO billing_channels
		(name,gpt_enabled,gpt_multiplier,gemini_enabled,gemini_multiplier,claude_enabled,claude_multiplier)
		VALUES ('渠道测试',true,2,false,3,true,4) RETURNING id`).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateBillingPlan(f.ctx, CreateBillingPlanParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "test family channel plan", f.now),
		Name:               "Family channel plan", Tier: BillingTierDay, PriceUSD: "2", AllowanceUSD: "4", MinPeriodCount: 1, Active: true,
		ModelIDs: []string{"billing-priced-model", "gemini-channel-model", "claude-channel-model"}, ChannelID: channelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 1)); err != nil {
		t.Fatal(err)
	}
	admit := func(id, model, provider string) (RequestAdmission, error) {
		params := billingIntegrationAdmission(f.user, f.device, f.key, id, f.now)
		params.Usage.Model, params.Billing.Model, params.UpstreamProvider = model, model, provider
		if provider == UpstreamProviderAnthropic {
			// This request was routed from a Gemini model whose channel is
			// closed. Pricing and funding use the resolved Claude model.
			params.Usage.RequestedModel = "gemini-channel-model"
		}
		return f.s.AdmitRequest(f.ctx, params)
	}
	_, err = admit("disabled-family-channel", "gemini-channel-model", UpstreamProviderAntigravity)
	var insufficient *InsufficientFundsError
	if !errors.As(err, &insufficient) || insufficient.RetryAfter != 0 {
		t.Fatalf("disabled family admitted or retry suggested: %v", err)
	}
	for _, tc := range []struct {
		requestID, model, provider, multiplier string
	}{
		{"gpt-family-channel", "billing-priced-model", UpstreamProviderCodex, "2"},
		{"claude-family-channel", "claude-channel-model", UpstreamProviderAnthropic, "4"},
		{"gemini-family-channel", "gemini-channel-model", UpstreamProviderAntigravity, "3"},
	} {
		if tc.provider == UpstreamProviderAntigravity {
			if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_channels SET gemini_enabled=true WHERE id=$1`, channelID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := admit(tc.requestID, tc.model, tc.provider); err != nil {
			t.Fatal(err)
		}
		channels, err := readTestBillingChannelSnapshot(f, tc.requestID)
		if err != nil || len(channels) != 1 {
			t.Fatalf("snapshot for %s = %+v, %v", tc.model, channels, err)
		}
		for _, channel := range channels {
			if channel.ID != channelID || !equalAllocationDecimal(channel.Multiplier, tc.multiplier) {
				t.Fatalf("snapshot for %s = %+v", tc.model, channel)
			}
		}
	}
	if _, err := f.s.CompleteUsageRequest(f.ctx, CompleteUsageRequestParams{
		RequestID: "claude-family-channel", State: "completed", HTTPStatus: 200, CompletedAt: f.now.Add(time.Second),
		InputTokens: 2_000_000, ActualModel: "claude-channel-model",
	}); err != nil {
		t.Fatal(err)
	}
	r, err := f.s.SettleBilling(f.ctx, "claude-family-channel", f.now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	assertBillingChannelSettlement(t, r, "5.000000000000", "4.000000000000", "1.000000000000")
}

func TestBillingRestrictedChannelFundingPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "2")
	const upstreamID = "e87a0d5703b731f8"
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_channels SET gpt_multiplier=0.5 WHERE is_default`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode)
		VALUES($1,'codex','available','shared')`, upstreamID); err != nil {
		t.Fatal(err)
	}
	plan := f.plan(t, BillingTierDay, 1)
	bought, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetPlanProviderScope(f.ctx, SetPlanProviderScopeParams{
		PlanID: plan.ID, Mode: PlanProviderScopeSelected, AccountIDs: []string{upstreamID},
		ActorUserID: f.actor.ID, At: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	const requestID = "restricted-channel-funding"
	admission, err := f.s.AdmitRequest(f.ctx, billingIntegrationAdmission(f.user, f.device, f.key, requestID, f.now))
	if err != nil {
		t.Fatal(err)
	}
	if admission.Billing.FundingRuleVersion != 5 || len(admission.Billing.OrderedFundingSources) != 0 ||
		!reflect.DeepEqual(admission.Billing.AllocationLayerKinds, []string{FundingLayerSubscription}) {
		t.Fatalf("channel scope admission = %+v", admission.Billing)
	}
	channels, err := readTestBillingChannelSnapshot(f, requestID)
	if err != nil || len(channels) != 1 || !equalAllocationDecimal(channels[*bought.Subscription.PeriodID].Multiplier, "0.5") {
		t.Fatalf("restricted funding snapshot = %+v, %v", channels, err)
	}
	if _, err := f.s.CompleteUsageRequest(f.ctx, CompleteUsageRequestParams{
		RequestID: requestID, State: "completed", HTTPStatus: 200, CompletedAt: f.now.Add(time.Second),
		InputTokens: 5_000_000, ActualModel: "billing-priced-model", UpstreamAccountID: upstreamID,
	}); err != nil {
		t.Fatal(err)
	}
	settled, err := f.s.SettleBilling(f.ctx, requestID, f.now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	assertBillingChannelSettlement(t, settled, "2.500000000000", "2.500000000000", "0.000000000000")
}

func TestBillingSellerPlanUsesNoChannelPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	f.fund(t, "2")
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE marketplace_settings SET enabled=true WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE billing_channels SET gpt_multiplier=7 WHERE is_default`); err != nil {
		t.Fatal(err)
	}
	seller := globalUsageIntegrationUser(t, f.ctx, f.s, "plan-seller", UserRoleMember)
	const upstreamID = "9f72a6bd8304acde"
	if _, err := f.s.db.ExecContext(f.ctx, `INSERT INTO upstream_accounts(id,provider,status,access_mode,owner_user_id)
		VALUES($1,'codex','available','shared',$2)`, upstreamID, seller.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := f.s.CreateSellerPlan(f.ctx, SellerPlanParams{UseOwnQuota: new(false),
		BillingWriteParams: billingIntegrationWrite(t, seller.ID, "test member channel exemption", f.now),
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
	if _, err := f.s.PurchaseBillingPlan(f.ctx, f.purchase(t, plan.BillingPlan, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetModelMultiplier(f.ctx, SetModelMultiplierParams{
		BillingWriteParams: billingIntegrationWrite(t, f.actor.ID, "test member plan model rate", f.now),
		Model:              "billing-priced-model", Multiplier: "2",
	}); err != nil {
		t.Fatal(err)
	}
	const requestID = "seller-channel-exemption"
	if _, err := f.s.AdmitRequest(f.ctx, billingIntegrationAdmission(f.user, f.device, f.key, requestID, f.now)); err != nil {
		t.Fatal(err)
	}
	if channels, err := readTestBillingChannelSnapshot(f, requestID); err != nil || len(channels) != 0 {
		t.Fatalf("seller plan captured a channel = %+v, %v", channels, err)
	}
	if _, err := f.s.CompleteUsageRequest(f.ctx, CompleteUsageRequestParams{
		RequestID: requestID, State: "completed", HTTPStatus: 200, CompletedAt: f.now.Add(time.Second),
		InputTokens: 2_000_000, ActualModel: "billing-priced-model", UpstreamAccountID: upstreamID,
	}); err != nil {
		t.Fatal(err)
	}
	settled, err := f.s.SettleBilling(f.ctx, requestID, f.now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	assertBillingChannelSettlement(t, settled, "4.000000000000", "4.000000000000", "0.000000000000")
}

func readTestBillingChannelSnapshot(f *billingPlanFixture, requestID string) (map[string]fundingChannel, error) {
	var channels map[string]fundingChannel
	var body []byte
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT channel_snapshot FROM billing_reservations WHERE request_id=$1`, requestID).Scan(&body); err != nil {
		return nil, err
	}
	err := json.Unmarshal(body, &channels)
	return channels, err
}

func assertBillingChannelSettlement(t *testing.T, reservation BillingReservation, cost, charged, uncovered string) {
	t.Helper()
	if reservation.ActualCostUSD == nil || *reservation.ActualCostUSD != cost ||
		reservation.ChargedUSD == nil || *reservation.ChargedUSD != charged ||
		reservation.UncoveredUSD == nil || *reservation.UncoveredUSD != uncovered {
		t.Fatalf("settlement = %+v, want %s cost, %s charged, %s uncovered", reservation, cost, charged, uncovered)
	}
}
