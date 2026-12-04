//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/config"
)

func TestBillingChannelMigrationBindsOnlyOfficialPlansPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := newInformationIntegrationStore(t, ctx)
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var upgrade Migration
	for _, migration := range migrations {
		if migration.Name == "0059_billing_channels.sql" {
			upgrade = migration
			break
		}
		if _, err := s.db.ExecContext(ctx, migration.SQL); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if upgrade.SQL == "" {
		t.Fatal("channel migration missing")
	}

	seller := globalUsageIntegrationUser(t, ctx, s, "prior-channel-seller", UserRoleMember)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO billing_plans
		(name,price_usd,tier,allowance_usd,active,deleted_at,seller_user_id,updated_by_user_id,period_days,model_ids)
		VALUES ('official current',1,'day',10,true,NULL,NULL,$1,1,'["family:gpt"]'),
		       ('official inactive',1,'day',10,false,NULL,NULL,$1,1,'["family:gpt"]'),
		       ('official deleted',1,'day',10,false,now(),NULL,$1,1,'["family:gpt"]'),
		       ('seller',1,'day',10,true,NULL,$1,$1,1,'["family:gpt"]')`, seller.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, upgrade.SQL); err != nil {
		t.Fatal(err)
	}
	channels, err := s.ListBillingChannels(ctx)
	if err != nil || len(channels) != 1 || !channels[0].IsDefault || channels[0].Name != "默认渠道" || channels[0].Revision != 1 {
		t.Fatalf("default channel = %+v, %v", channels, err)
	}
	for _, family := range billingChannelFamilies {
		setting := channels[0].Families[family]
		if !setting.Enabled || setting.Multiplier != "1.000000000000" {
			t.Fatalf("default setting %s = %+v", family, setting)
		}
	}
	var officials, sellers, versionChanges int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE seller_user_id IS NULL AND channel_id=$1),
		count(*) FILTER (WHERE seller_user_id IS NOT NULL AND channel_id IS NULL),
		count(*) FILTER (WHERE version<>1) FROM billing_plans`, channels[0].ID).Scan(&officials, &sellers, &versionChanges); err != nil {
		t.Fatal(err)
	}
	if officials != 3 || sellers != 1 || versionChanges != 0 {
		t.Fatalf("channel backfill changed rows or versions: officials=%d sellers=%d changed=%d", officials, sellers, versionChanges)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE billing_plans SET channel_id=$1 WHERE seller_user_id IS NOT NULL`, channels[0].ID); !errors.Is(mapDBError("assign seller channel", err), ErrInvalid) {
		t.Fatalf("seller channel assignment: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE billing_plans SET channel_id=NULL WHERE seller_user_id IS NULL`); !errors.Is(mapDBError("remove official channel", err), ErrInvalid) {
		t.Fatalf("official channel removal: %v", err)
	}
}

func TestBillingChannelWritesAndPlanBindingsPostgresIntegration(t *testing.T) {
	f := newBillingPlanFixture(t)
	s, ctx := f.s, f.ctx
	write := func() BillingWriteParams {
		return billingIntegrationWrite(t, f.actor.ID, "manage channels", f.now)
	}
	channels, err := s.ListBillingChannels(ctx)
	if err != nil || len(channels) != 1 || !channels[0].IsDefault {
		t.Fatalf("default channel = %+v, %v", channels, err)
	}
	defaultChannel := channels[0]
	defaultChannel.Families[config.ModelFamilyClaude] = BillingChannelFamily{Enabled: true, Multiplier: "1.5"}
	changed, err := s.UpdateBillingChannel(ctx, BillingChannelWriteParams{BillingWriteParams: write(), ChannelID: defaultChannel.ID,
		Name: defaultChannel.Name, Revision: defaultChannel.Revision, Families: defaultChannel.Families})
	if err != nil || changed.Families[config.ModelFamilyClaude].Multiplier != "1.500000000000" || changed.Revision != 2 {
		t.Fatalf("default channel edit: %+v, %v", changed, err)
	}
	if err := s.DeleteBillingChannel(ctx, DeleteBillingChannelParams{BillingWriteParams: write(), ChannelID: changed.ID, Revision: changed.Revision}); !errors.Is(err, ErrDefaultBillingChannel) {
		t.Fatalf("default channel delete: %v", err)
	}
	if _, err := s.UpdateBillingChannel(ctx, BillingChannelWriteParams{BillingWriteParams: write(), ChannelID: changed.ID,
		Name: "新名字", Revision: changed.Revision, Families: changed.Families}); !errors.Is(err, ErrDefaultBillingChannel) {
		t.Fatalf("default channel rename: %v", err)
	}
	changed.Families[config.ModelFamilyGemini] = BillingChannelFamily{Enabled: false, Multiplier: "1"}
	if _, err := s.UpdateBillingChannel(ctx, BillingChannelWriteParams{BillingWriteParams: write(), ChannelID: changed.ID,
		Name: changed.Name, Revision: changed.Revision, Families: changed.Families}); !errors.Is(err, ErrDefaultBillingChannel) {
		t.Fatalf("default family disable: %v", err)
	}

	create := BillingChannelWriteParams{BillingWriteParams: write(), Name: "折扣渠道", Families: map[string]BillingChannelFamily{
		config.ModelFamilyGPT:    {Enabled: true, Multiplier: "0.500"},
		config.ModelFamilyGemini: {Enabled: false, Multiplier: "1"},
		config.ModelFamilyClaude: {Enabled: true, Multiplier: "2.5"},
	}}
	custom, err := s.CreateBillingChannel(ctx, create)
	if err != nil || custom.ID == "" || custom.IsDefault || custom.Revision != 1 || custom.Families[config.ModelFamilyGPT].Multiplier != "0.500000000000" {
		t.Fatalf("create channel: %+v, %v", custom, err)
	}
	customRetry, err := s.CreateBillingChannel(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, custom, customRetry)

	plan := f.plan(t, BillingTierDay, 1)
	if plan.ChannelID != defaultChannel.ID {
		t.Fatalf("new plan fallback channel: %+v", plan)
	}
	rebind := f.edit(t, plan)
	rebind.ChannelID = custom.ID
	rebound, err := s.UpdateBillingPlan(ctx, rebind)
	if err != nil || rebound.Version != plan.Version+1 || rebound.ChannelID != custom.ID {
		t.Fatalf("rebind channel: %+v, %v", rebound, err)
	}
	catalog, err := s.ListBillingPlans(ctx, false)
	if err != nil || len(catalog) != 1 || catalog[0].ChannelID != custom.ID {
		t.Fatalf("official plan list: %+v, %v", catalog, err)
	}
	market, err := s.MarketPlans(ctx, f.user.ID)
	if err != nil || len(market) != 1 || market[0].ChannelID != custom.ID {
		t.Fatalf("market plan list: %+v, %v", market, err)
	}
	deleteCustom := DeleteBillingChannelParams{BillingWriteParams: write(), ChannelID: custom.ID, Revision: custom.Revision}
	if err := s.DeleteBillingChannel(ctx, deleteCustom); !errors.Is(err, ErrBillingChannelInUse) {
		t.Fatalf("delete assigned channel: %v", err)
	}
	f.fund(t, "7")
	if _, err := s.PurchaseBillingPlan(ctx, f.purchase(t, plan, plan.Version, 1)); !errors.Is(err, ErrBillingPlanChanged) {
		t.Fatalf("stale purchase after rebinding = %v", err)
	}
	purchase := f.purchase(t, rebound, rebound.Version, 1)
	purchased, err := s.PurchaseBillingPlan(ctx, purchase)
	if err != nil || purchased.Plan.Channel == nil || purchased.Plan.Channel.ID != custom.ID {
		t.Fatalf("purchase channel: %+v, %v", purchased.Plan, err)
	}
	rebind = f.edit(t, rebound)
	rebind.ChannelID = defaultChannel.ID
	if _, err := s.UpdateBillingPlan(ctx, rebind); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBillingChannel(ctx, deleteCustom); err != nil {
		t.Fatalf("delete unused channel: %v", err)
	}
	if err := s.DeleteBillingChannel(ctx, deleteCustom); err != nil {
		t.Fatalf("replay channel delete: %v", err)
	}
	replayed, err := s.PurchaseBillingPlan(ctx, purchase)
	if err != nil {
		t.Fatal(err)
	}
	assertBillingPlanReplay(t, purchased, replayed)
}
