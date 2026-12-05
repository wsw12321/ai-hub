package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

// ErrBillingPlanChanged requires a fresh quote and explicit confirmation.
var ErrBillingPlanChanged = fmt.Errorf("billing plan or subscription configuration changed: %w", ErrConflict)

type BillingPlan struct {
	AmountTiers    []BillingPlanAmountTier `json:"amount_tiers,omitempty"`
	PeriodDays     int                     `json:"period_days"`
	ModelIDs       []string                `json:"model_ids"`
	ChannelID      string                  `json:"channel_id,omitempty"`
	Channel        *BillingChannel         `json:"channel,omitempty"`
	DeletedAt      *time.Time              `json:"deleted_at,omitempty"`
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	PriceUSD       string                  `json:"price_usd,omitempty"`
	Tier           string                  `json:"tier"`
	AllowanceUSD   string                  `json:"allowance_usd,omitempty"`
	MinPeriodCount int                     `json:"min_period_count"`
	Active         bool                    `json:"active"`
	Version        int64                   `json:"version"`
	CreatedAt      time.Time               `json:"created_at"`
	UpdatedAt      time.Time               `json:"updated_at"`
	// PurchaseLimit caps the subscriptions buyers may buy from the plan until
	// its merchant resets PurchasedCount (migration 0062). 0 means no limit.
	PurchaseLimit int `json:"purchase_limit,omitempty"`
	// PurchasedCount and PurchasesCountedSince are for the plan's merchant;
	// a buyer's view leaves them out (HidePurchasedCount).
	PurchasedCount        int64      `json:"purchased_count,omitempty"`
	PurchasesCountedSince *time.Time `json:"purchases_counted_since,omitempty"`
	// PurchasesRemaining is set only for a limited plan.
	PurchasesRemaining *int64 `json:"purchases_remaining,omitempty"`
}

type CreateBillingPlanParams struct {
	BillingWriteParams
	AmountTiers                        []BillingPlanAmountTier
	PeriodDays                         int
	ModelIDs                           []string
	ChannelID                          string
	Name, PriceUSD, Tier, AllowanceUSD string
	MinPeriodCount                     int
	Active                             bool
	PurchaseLimit                      *int // nil means no limit
}

type UpdateBillingPlanParams struct {
	BillingWriteParams
	AmountTiers                        []BillingPlanAmountTier
	PeriodDays                         int
	ModelIDs                           []string
	ChannelID                          string
	PlanID                             string
	Version                            int64
	Name, PriceUSD, Tier, AllowanceUSD string
	MinPeriodCount                     int
	Active                             bool
	PurchaseLimit                      *int // nil keeps the current limit
}

const MaxBillingPlanQuantity = 99

type PurchaseBillingPlanParams struct {
	BillingWriteParams
	UserID, PlanID                         string
	PlanVersion, SubscriptionConfigVersion int64
	PeriodCount                            int
	Quantity                               int    // zero defaults to one for existing callers
	AmountUSD                              string // per subscription, per period, for an amount-tier plan
	// AcknowledgeThirdParty is the buyer's consent that a member-run API
	// supplier may serve a seller plan and see those requests.
	AcknowledgeThirdParty bool
	LocalSupplierBases    []string // canonical bases from deployment configuration
	// DiscountRatio is the official discount ratio the buyer confirmed. Empty
	// means "1": no discount. Seller plans ignore it.
	DiscountRatio string
}

type RenewBillingSubscriptionParams struct {
	BillingWriteParams
	SubscriptionID                         string
	UserID, Tier                           string
	PlanVersion, SubscriptionConfigVersion int64
	PeriodCount                            int
	AmountUSD                              string
	AcknowledgeThirdParty                  bool
	LocalSupplierBases                     []string
	DiscountRatio                          string
}

type BillingPlanTransaction struct {
	Quantity      int                        `json:"quantity"`
	Subscriptions []BillingSubscriptionState `json:"subscriptions"`
	Plan          BillingPlan                `json:"plan"`
	PeriodCount   int                        `json:"period_count"`
	TotalUSD      string                     `json:"total_usd"`
	BalanceUSD    string                     `json:"balance_usd"`
	Subscription  BillingSubscriptionState   `json:"subscription"`
	Ledger        BillingLedgerEntry         `json:"ledger"`
	// Discount is set when an official discount reduced TotalUSD.
	Discount *PlanDiscountApplied `json:"discount,omitempty"`
}

// This is stored alongside the ledger so replay never consults mutable plans,
// balances, subscriptions, or spent period snapshots.
type billingTransactionSnapshot struct {
	Quantity                int                        `json:"quantity,omitempty"`
	AdditionalSubscriptions []BillingSubscriptionState `json:"additional_subscriptions,omitempty"`
	Plan                    *BillingPlan               `json:"plan,omitempty"`
	PeriodCount             int                        `json:"period_count,omitempty"`
	TotalUSD                string                     `json:"total_usd,omitempty"`
	BalanceUSD              string                     `json:"balance_usd,omitempty"`
	Subscription            *BillingSubscriptionState  `json:"subscription,omitempty"`
	Discount                *PlanDiscountApplied       `json:"discount,omitempty"`
}

func billingPlanAuditMetadata(plan BillingPlan) map[string]any {
	metadata := map[string]any{"id": plan.ID, "name": plan.Name, "price_usd": plan.PriceUSD,
		"tier": plan.Tier, "allowance_usd": plan.AllowanceUSD, "min_period_count": plan.MinPeriodCount,
		"active": plan.Active, "version": plan.Version, "period_days": plan.PeriodDays, "model_ids": plan.ModelIDs}
	if plan.PurchaseLimit != 0 {
		metadata["purchase_limit"] = plan.PurchaseLimit
	}
	if plan.ChannelID != "" {
		metadata["channel_id"] = plan.ChannelID
	}
	if len(plan.AmountTiers) != 0 {
		// The ledger snapshot holds the full schedule. Audit metadata is size-limited.
		metadata["amount_tier_count"] = len(plan.AmountTiers)
	}
	return metadata
}

const fixedBillingPlanColumns = `id,name,COALESCE(price_usd::text,''),tier,COALESCE(allowance_usd::text,''),min_period_count,active,version,created_at,updated_at,period_days,model_ids,deleted_at`
const billingPlanColumns = fixedBillingPlanColumns + `,amount_tiers`

const billingPlanChannelProjection = `,(SELECT ` + billingChannelJSON + ` FROM billing_channels c WHERE c.id=channel_id)`

func billingPlanColumnsWithChannel(hasChannels bool) string {
	if hasChannels {
		return billingPlanColumns + billingPlanChannelProjection
	}
	return billingPlanColumns
}

func scanBillingPlan(row rowScanner) (BillingPlan, error) {
	return scanBillingPlanWithChannel(row, false)
}

func scanBillingPlanWithChannel(row rowScanner, hasChannels bool) (BillingPlan, error) {
	var p BillingPlan
	var models, tiers, channel []byte
	fields := []any{&p.ID, &p.Name, &p.PriceUSD, &p.Tier, &p.AllowanceUSD, &p.MinPeriodCount, &p.Active, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.PeriodDays, &models, &p.DeletedAt, &tiers}
	if hasChannels {
		fields = append(fields, &channel)
	}
	err := row.Scan(fields...)
	if err == nil {
		err = json.Unmarshal(models, &p.ModelIDs)
	}
	if err == nil && tiers != nil {
		err = json.Unmarshal(tiers, &p.AmountTiers)
	}
	if err == nil {
		err = p.decodeChannel(channel)
	}
	return p, err
}

func (p *BillingPlan) decodeChannel(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var channel BillingChannel
	if err := json.Unmarshal(raw, &channel); err != nil {
		return err
	}
	p.Channel, p.ChannelID = &channel, channel.ID
	return nil
}

// ListBillingPlans lists platform plans. Seller plans are listed by the
// marketplace and seller routes.
func (s *Store) ListBillingPlans(ctx context.Context, includeInactive bool) ([]BillingPlan, error) {
	columns := fixedBillingPlanColumns + `,NULL::jsonb`
	platformOnly := ""
	// Upgrade checks also list the catalog on historical schemas. The seller
	// and custom pricing columns arrived in different migrations.
	var sellers, customAmounts, hasChannels bool
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE attname='seller_user_id') > 0,
		count(*) FILTER (WHERE attname='amount_tiers') > 0, `+billingChannelSchemaSQL+` FROM pg_attribute
		WHERE attrelid='billing_plans'::regclass AND NOT attisdropped`).Scan(&sellers, &customAmounts, &hasChannels); err != nil {
		return nil, mapDBError("check plan catalog schema", err)
	}
	if customAmounts {
		columns = billingPlanColumns
	}
	if sellers {
		platformOnly = ` AND seller_user_id IS NULL`
	}
	if hasChannels {
		columns += billingPlanChannelProjection
	}
	// #nosec G202 -- columns and predicate are fixed SQL fragments; includeInactive is bound.
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM billing_plans WHERE deleted_at IS NULL AND (active OR $1)`+platformOnly+` ORDER BY created_at,id`, includeInactive)
	if err != nil {
		return nil, mapDBError("list billing plans", err)
	}
	defer rows.Close()
	plans := make([]BillingPlan, 0)
	ids := make([]string, 0)
	for rows.Next() {
		p, err := scanBillingPlanWithChannel(rows, hasChannels)
		if err != nil {
			return nil, mapDBError("scan billing plan", err)
		}
		plans = append(plans, p)
		ids = append(ids, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, mapDBError("iterate billing plans", err)
	}
	purchases, err := s.planPurchaseStates(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range plans {
		plans[i].applyPurchaseState(purchases[plans[i].ID])
	}
	return plans, nil
}

func normalizeBillingPlan(p *BillingPlan) error {
	p.Name = strings.TrimSpace(p.Name)
	if len([]rune(p.Name)) < 1 || len([]rune(p.Name)) > 100 {
		return fmt.Errorf("%w: plan name must contain 1 to 100 characters", ErrInvalid)
	}
	var err error
	p.PeriodDays, err = normalizeBillingPeriodDays(p.Tier, p.PeriodDays)
	if err != nil {
		return err
	}
	p.ModelIDs, err = normalizeBillingModels(p.ModelIDs)
	if err != nil {
		return err
	}
	if p.MinPeriodCount < 1 || p.MinPeriodCount > 99 {
		return fmt.Errorf("%w: minimum purchase count must be between 1 and 99", ErrInvalid)
	}
	if len(p.AmountTiers) > 0 {
		if p.PriceUSD != "" || p.AllowanceUSD != "" {
			return fmt.Errorf("%w: custom amount plans cannot have fixed prices or allowances", ErrInvalid)
		}
		p.AmountTiers, err = normalizeBillingPlanAmountTiers(p.AmountTiers)
		return err
	}
	p.PriceUSD, err = decimal.ParseRate(p.PriceUSD)
	if err != nil {
		return fmt.Errorf("%w: invalid plan price", ErrInvalid)
	}
	p.AllowanceUSD, err = decimal.ParseRate(p.AllowanceUSD)
	if err != nil {
		return fmt.Errorf("%w: invalid plan allowance", ErrInvalid)
	}
	return nil
}

func (s *Store) CreateBillingPlan(ctx context.Context, params CreateBillingPlanParams) (BillingPlan, error) {
	if params.MinPeriodCount == 0 {
		params.MinPeriodCount = 1
	}
	return s.writeBillingPlan(ctx, params.BillingWriteParams, BillingPlan{AmountTiers: params.AmountTiers, PeriodDays: params.PeriodDays, ModelIDs: params.ModelIDs, ChannelID: params.ChannelID, Name: params.Name, PriceUSD: params.PriceUSD, Tier: params.Tier, AllowanceUSD: params.AllowanceUSD, MinPeriodCount: params.MinPeriodCount, Active: params.Active}, params.PurchaseLimit, true, nil)
}

func (s *Store) UpdateBillingPlan(ctx context.Context, params UpdateBillingPlanParams) (BillingPlan, error) {
	if params.PlanID == "" || params.Version < 1 {
		return BillingPlan{}, fmt.Errorf("%w: plan and version are required", ErrInvalid)
	}
	return s.writeBillingPlan(ctx, params.BillingWriteParams, BillingPlan{AmountTiers: params.AmountTiers, PeriodDays: params.PeriodDays, ModelIDs: params.ModelIDs, ChannelID: params.ChannelID, ID: params.PlanID, Version: params.Version, Name: params.Name, PriceUSD: params.PriceUSD, Tier: params.Tier, AllowanceUSD: params.AllowanceUSD, MinPeriodCount: params.MinPeriodCount, Active: params.Active}, params.PurchaseLimit, false, nil)
}

// sellerPlanWrite carries the seller side of a plan write (stage 4). A nil
// value writes a platform plan, which only ever matches platform plans.
type sellerPlanWrite struct {
	SellerUserID string
	Description  string
}

// writeBillingPlan creates or edits a plan. A nil purchaseLimit keeps the
// current limit, or none for a new plan; the limit never changes the plan's
// version or returns a seller plan to review.
func (s *Store) writeBillingPlan(ctx context.Context, params BillingWriteParams, plan BillingPlan, purchaseLimit *int, create bool, seller *sellerPlanWrite) (BillingPlan, error) {
	var result BillingPlan
	if err := validateBillingWrite(params); err != nil {
		return result, err
	}
	if purchaseLimit != nil && (*purchaseLimit < 0 || *purchaseLimit > MaxPlanPurchaseLimit) {
		return result, fmt.Errorf("%w: purchase limit must be between 0 and %d", ErrInvalid, MaxPlanPurchaseLimit)
	}
	if err := normalizeBillingPlan(&plan); err != nil {
		return result, err
	}
	if seller != nil {
		if len(plan.AmountTiers) != 0 {
			return result, fmt.Errorf("%w: custom amount tiers require a platform plan", ErrInvalid)
		}
		description, err := normalizePlanDescription(seller.Description)
		if err != nil || !validUUIDText(seller.SellerUserID) || seller.SellerUserID != params.ActorUserID {
			return result, fmt.Errorf("%w: invalid seller plan", ErrInvalid)
		}
		seller.Description = description
	}
	if plan.ChannelID != "" && (seller != nil || !validUUIDText(plan.ChannelID)) {
		return result, fmt.Errorf("%w: invalid billing plan channel", ErrInvalid)
	}
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	opType := "plan_update"
	if create {
		opType = "plan_create"
	}
	fingerprintParts := []string{opType, params.ActorUserID, params.Reason, plan.ID, strconv.FormatInt(plan.Version, 10), plan.Name, plan.PriceUSD, plan.Tier, plan.AllowanceUSD, strconv.Itoa(plan.MinPeriodCount), strconv.FormatBool(plan.Active), strconv.Itoa(plan.PeriodDays), strings.Join(plan.ModelIDs, ",")}
	var tiersJSON []byte
	if len(plan.AmountTiers) != 0 {
		tiersJSON, _ = json.Marshal(plan.AmountTiers)
		fingerprintParts = append(fingerprintParts, "amount_tiers", string(tiersJSON))
	}
	if seller != nil {
		fingerprintParts = append(fingerprintParts, "seller", seller.SellerUserID, seller.Description)
	}
	if plan.ChannelID != "" {
		fingerprintParts = append(fingerprintParts, "channel", plan.ChannelID)
	}
	if purchaseLimit != nil {
		fingerprintParts = append(fingerprintParts, "purchase_limit", strconv.Itoa(*purchaseLimit))
	}
	fingerprint := billingOperationFingerprint(fingerprintParts...)
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		if seller != nil {
			// The seller's account lock serializes the per-seller plan limit.
			if err := lockBillingAccountTx(ctx, tx, seller.SellerUserID); err != nil {
				return err
			}
		}
		created, replayID, err := claimBillingOperationTx(ctx, tx, params, opType, "", fingerprint)
		if err != nil {
			return err
		}
		if !created {
			entry, err := replayBillingLedgerTx(ctx, tx, *replayID)
			if err != nil {
				return err
			}
			var snap billingTransactionSnapshot
			if err := json.Unmarshal(entry.TransactionSnapshot, &snap); err != nil {
				return fmt.Errorf("read plan operation snapshot: %w", err)
			}
			if snap.Plan == nil {
				return fmt.Errorf("plan operation snapshot missing: %w", ErrConflict)
			}
			result = *snap.Plan
			return nil
		}
		if err := validateBillingModelsTx(ctx, tx, plan.ModelIDs); err != nil {
			return err
		}
		var hasChannels bool
		if seller == nil {
			hasChannels, err = billingChannelSchema(ctx, tx)
			if err != nil {
				return err
			}
		}
		modelsJSON, _ := json.Marshal(plan.ModelIDs)
		switch {
		case create && seller != nil:
			if err := sellerPlanCreateAllowedTx(ctx, tx, seller.SellerUserID); err != nil {
				return err
			}
			result, err = scanBillingPlan(tx.QueryRowContext(ctx, `INSERT INTO billing_plans (name,price_usd,tier,allowance_usd,min_period_count,active,created_at,updated_at,updated_by_user_id,period_days,model_ids,seller_user_id,review_status,description) VALUES ($1,$2::numeric,$3,$4::numeric,$5,$6,$7,$7,$8,$9,$10::jsonb,$8,'draft',$11) RETURNING `+billingPlanColumns, plan.Name, plan.PriceUSD, plan.Tier, plan.AllowanceUSD, plan.MinPeriodCount, plan.Active, params.At, params.ActorUserID, plan.PeriodDays, modelsJSON, seller.Description))
		case create:
			result, err = createPlatformBillingPlanTx(ctx, tx, params, plan, modelsJSON, tiersJSON, hasChannels)
		case seller != nil:
			result, err = updateSellerPlanTx(ctx, tx, params, plan, *seller, modelsJSON)
		default:
			result, err = updatePlatformBillingPlanTx(ctx, tx, params, plan, modelsJSON, tiersJSON, hasChannels)
		}
		if err != nil {
			return mapDBError("save billing plan", err)
		}
		purchases, err := savePlanPurchaseLimitTx(ctx, tx, result.ID, purchaseLimit, params.At)
		if err != nil {
			return err
		}
		result.applyPurchaseState(purchases)
		snapshot, err := json.Marshal(billingTransactionSnapshot{Plan: &result})
		if err != nil {
			return err
		}
		var ledgerID int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries (operation_id,entry_type,reason,actor_user_id,created_at,transaction_snapshot) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, params.OperationID, opType, params.Reason, params.ActorUserID, params.At, snapshot).Scan(&ledgerID); err != nil {
			return mapDBError("record plan ledger", err)
		}
		if err := finishBillingOperationTx(ctx, tx, params.OperationID, ledgerID); err != nil {
			return err
		}
		return appendBillingAuditTx(ctx, tx, params, "billing."+opType, "billing_plan", result.ID, map[string]any{"operation_id": params.OperationID, "plan": billingPlanAuditMetadata(result)})
	})
	return result, err
}

func createPlatformBillingPlanTx(ctx context.Context, tx *sql.Tx, params BillingWriteParams, plan BillingPlan, models, tiers []byte, hasChannels bool) (BillingPlan, error) {
	columns, values := "", ""
	args := []any{plan.Name, valueOrNil(plan.PriceUSD), plan.Tier, valueOrNil(plan.AllowanceUSD), plan.MinPeriodCount, plan.Active,
		params.At, params.ActorUserID, plan.PeriodDays, models, tiers}
	var channel *BillingChannel
	if hasChannels {
		selected, err := resolveBillingPlanChannelTx(ctx, tx, plan.ChannelID)
		if err != nil {
			return BillingPlan{}, err
		}
		channel = &selected
		columns, values = ",channel_id", ",$12::uuid"
		args = append(args, channel.ID)
	}
	// #nosec G202 -- optional fragments are fixed SQL; every value is bound.
	saved, err := scanBillingPlan(tx.QueryRowContext(ctx, `INSERT INTO billing_plans
		(name,price_usd,tier,allowance_usd,min_period_count,active,created_at,updated_at,updated_by_user_id,period_days,model_ids,amount_tiers`+columns+`)
		VALUES ($1,$2::numeric,$3,$4::numeric,$5,$6,$7,$7,$8,$9,$10::jsonb,$11::jsonb`+values+`)
		RETURNING `+billingPlanColumns, args...))
	if err == nil && channel != nil {
		saved.Channel, saved.ChannelID = channel, channel.ID
	}
	return saved, err
}

func updatePlatformBillingPlanTx(ctx context.Context, tx *sql.Tx, params BillingWriteParams, plan BillingPlan, models, tiers []byte, hasChannels bool) (BillingPlan, error) {
	// #nosec G202 -- the projection is fixed SQL; the ID is bound.
	current, err := scanBillingPlanWithChannel(tx.QueryRowContext(ctx, `SELECT `+billingPlanColumnsWithChannel(hasChannels)+` FROM billing_plans WHERE id=$1 FOR UPDATE`, plan.ID), hasChannels)
	if err != nil {
		return BillingPlan{}, mapDBError("lock billing plan", err)
	}
	if current.DeletedAt != nil || current.Version != plan.Version {
		return BillingPlan{}, ErrBillingPlanChanged
	}
	if err := requirePlatformPlanTx(ctx, tx, plan.ID); err != nil {
		return BillingPlan{}, err
	}

	var channel *BillingChannel
	setChannel, channelChanged := "", ""
	args := []any{plan.ID, plan.Name, valueOrNil(plan.PriceUSD), plan.Tier, valueOrNil(plan.AllowanceUSD), plan.MinPeriodCount, plan.Active,
		params.At, params.ActorUserID, plan.PeriodDays, models, tiers}
	if hasChannels {
		if plan.ChannelID == "" {
			plan.ChannelID = current.ChannelID
		}
		selected, err := resolveBillingPlanChannelTx(ctx, tx, plan.ChannelID)
		if err != nil {
			return BillingPlan{}, err
		}
		channel = &selected
		setChannel, channelChanged = ",channel_id=$13::uuid", " OR channel_id IS DISTINCT FROM $13::uuid"
		args = append(args, selected.ID)
	}

	// #nosec G202 -- optional fragments are fixed SQL; every value is bound.
	saved, err := scanBillingPlan(tx.QueryRowContext(ctx, `UPDATE billing_plans SET
		version=version+CASE WHEN (name,price_usd,tier,allowance_usd,min_period_count,active,period_days,model_ids,amount_tiers)
			IS DISTINCT FROM ($2::text,$3::numeric,$4::text,$5::numeric,$6::integer,$7::boolean,$10::integer,$11::jsonb,$12::jsonb)`+channelChanged+`
			THEN 1 ELSE 0 END,
		name=$2,price_usd=$3::numeric,tier=$4,allowance_usd=$5::numeric,min_period_count=$6,active=$7,updated_at=$8,
		updated_by_user_id=$9,period_days=$10,model_ids=$11::jsonb,amount_tiers=$12::jsonb`+setChannel+`
		WHERE id=$1 RETURNING `+billingPlanColumns, args...))
	if err == nil && channel != nil {
		saved.Channel, saved.ChannelID = channel, channel.ID
	}
	return saved, err
}

// Fixed 24-hour days are added as seconds, avoiding time.Duration's 292-year
// limit. The public JSON time representation bounds supported dates to 9999.
func billingPlanExpiry(start time.Time, tier string, count int) (time.Time, error) {
	start = start.UTC()
	duration, err := billingPeriodDuration(tier)
	if err != nil {
		return time.Time{}, err
	}
	if count < 1 || count > math.MaxInt32 || start.Year() < 1 || start.Year() > 9999 {
		return time.Time{}, fmt.Errorf("%w: subscription duration exceeds supported range", ErrInvalid)
	}
	seconds := int64(count) * int64(duration/time.Second)
	value := start.AddDate(0, 0, int(seconds/86400))
	if value.Year() > 9999 || !value.After(start) {
		return time.Time{}, fmt.Errorf("%w: subscription expiry exceeds supported range", ErrInvalid)
	}
	return value, nil
}

func advanceBillingPeriod(previousEnd, at time.Time, tier string, current int) (time.Time, time.Time, int, error) {
	duration, err := billingPeriodDuration(tier)
	if err != nil {
		return time.Time{}, time.Time{}, 0, err
	}
	at = at.UTC()
	start := previousEnd.UTC()
	advance := int64(1)
	if previousEnd.IsZero() {
		start = at
	} else {
		seconds := at.Unix() - start.Unix()
		if at.Nanosecond() < start.Nanosecond() {
			seconds--
		}
		if seconds < 0 || at.Year() < 1 || at.Year() > 9999 || start.Year() < 1 || start.Year() > 9999 {
			return time.Time{}, time.Time{}, 0, fmt.Errorf("%w: invalid subscription period time", ErrInvalid)
		}
		elapsed := seconds / int64(duration/time.Second)
		advance += elapsed
		if elapsed > 0 {
			start, err = billingPlanExpiry(start, tier, int(elapsed))
			if err != nil {
				return time.Time{}, time.Time{}, 0, err
			}
		}
	}
	if current < 1 || advance > math.MaxInt32-int64(current) {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("%w: subscription period number exceeds supported range", ErrInvalid)
	}
	end, err := billingPlanExpiry(start, tier, 1)
	return start, end, current + int(advance), err
}

const billingSubscriptionStateColumns = `s.id,s.tier,s.enabled,s.allowance_usd::text,s.period_count,s.current_period_number,s.expires_at,p.id,p.starts_at,p.ends_at,p.remaining_usd::text,s.updated_at,s.config_version,
 CASE WHEN bp.deleted_at IS NULL AND bp.id IS NOT NULL THEN to_jsonb(bp) || jsonb_build_object('price_usd',bp.price_usd::text,'allowance_usd',bp.allowance_usd::text) END,
 s.name,s.period_days,s.model_ids,s.priority,s.charge_enabled,
 COALESCE((SELECT jsonb_agg(jsonb_build_object('id',e.id,'starts_at',e.starts_at,'ends_at',e.ends_at,'tier',e.tier,'period_days',e.period_days,'allowance_usd',e.allowance_usd::text,'model_ids',e.model_ids,'period_count',e.period_count,'first_period_number',e.first_period_number,'plan',e.plan_snapshot) ORDER BY e.starts_at,e.id) FROM billing_subscription_entitlements e WHERE e.subscription_id=s.id AND e.superseded_at IS NULL AND (e.ends_at IS NULL OR p.starts_at IS NULL OR e.ends_at>p.starts_at)),'[]')`
const billingSubscriptionStateJoins = ` FROM billing_subscriptions s LEFT JOIN billing_subscription_periods p ON p.id=s.current_period_id LEFT JOIN billing_plans bp ON bp.id=s.plan_id `

func readBillingSubscriptionStateTx(ctx context.Context, tx *sql.Tx, userID, subscriptionID string, at time.Time) (BillingSubscriptionState, error) {
	value, err := subscriptionStateFromPeriodRow(tx.QueryRowContext(ctx, `SELECT `+billingSubscriptionStateColumns+billingSubscriptionStateJoins+` WHERE s.user_id=$1 AND s.id=$2`, userID, subscriptionID))
	value.CanRenew = value.Plan != nil && value.Enabled && value.ExpiresAt != nil && value.ExpiresAt.After(at)
	return value, mapDBError("read subscription state", err)
}

// Caller holds the account and, for purchases, the catalog shared lock.
func reopenBillingSubscriptionTx(ctx context.Context, tx *sql.Tx, params PutSubscriptionParams, allowance string, plan *BillingPlan) (BillingSubscriptionState, error) {
	var empty BillingSubscriptionState
	if err := validateBillingModelsTx(ctx, tx, params.ModelIDs); err != nil {
		return empty, err
	}
	var err error
	subscriptionID := params.SubscriptionID
	if subscriptionID == "" {
		subscriptionID, err = newUUID()
		if err != nil {
			return empty, err
		}
	} else {
		var periodID sql.NullString
		var previousStart sql.NullTime
		if err := tx.QueryRowContext(ctx, `SELECT s.current_period_id,p.starts_at FROM billing_subscriptions s LEFT JOIN billing_subscription_periods p ON p.id=s.current_period_id WHERE s.user_id=$1 AND s.id=$2 FOR UPDATE OF s`, params.UserID, subscriptionID).Scan(&periodID, &previousStart); err != nil {
			return empty, mapDBError("lock subscription for reopen", err)
		}
		if previousStart.Valid && params.At.Before(previousStart.Time) {
			return empty, fmt.Errorf("%w: replacement precedes current period", ErrInvalid)
		}
		if periodID.Valid {
			if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_periods SET closed_at=$2,close_reason='modified' WHERE id=$1 AND closed_at IS NULL AND $2>=starts_at`, periodID.String, params.At); err != nil {
				return empty, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements SET superseded_at=$2 WHERE subscription_id=$1 AND superseded_at IS NULL`, subscriptionID, params.At); err != nil {
			return empty, mapDBError("retire replaced subscription entitlements", err)
		}
	}
	var expiresAt *time.Time
	if params.PeriodCount > 0 {
		expiry, err := billingExpiryDays(params.At, params.PeriodDays, params.PeriodCount)
		if err != nil {
			return empty, err
		}
		expiresAt = &expiry
	}
	modelJSON, _ := json.Marshal(params.ModelIDs)
	if params.SubscriptionID == "" {
		// A purchase records the plan it came from for good (migration 0053):
		// the plan's provider scope keeps deciding which accounts the
		// subscription pays for. A replayed older schema (upgrade tests) has
		// no such column.
		sourceColumn, sourceValue := "", ""
		args := []any{subscriptionID, params.UserID, params.Name, params.Tier, allowance, params.PeriodCount, timeOrNil(expiresAt), params.At, params.PeriodDays, modelJSON}
		if plan != nil {
			scoped, err := planScopeSchemaTx(ctx, tx)
			if err != nil {
				return empty, err
			}
			if scoped {
				sourceColumn, sourceValue = ",source_plan_id", ",$11"
				args = append(args, plan.ID)
			}
		}
		// #nosec G202 -- the optional column and placeholder are fixed SQL.
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_subscriptions(id,user_id,name,tier,enabled,allowance_usd,period_count,current_period_number,expires_at,created_at,updated_at,period_days,model_ids,models_initialized`+sourceColumn+`) VALUES($1,$2,$3,$4,true,$5::numeric,$6,1,$7,$8,$8,$9,$10::jsonb,true`+sourceValue+`)`, args...); err != nil {
			return empty, mapDBError("create billing subscription", err)
		}
	}
	entitlementID, _, err := insertBillingEntitlementTx(ctx, tx, params.UserID, subscriptionID, params.At, params.Tier, params.PeriodDays, params.PeriodCount, 1, allowance, params.ModelIDs, plan, params.At)
	if err != nil {
		return empty, err
	}
	periodID, err := newUUID()
	if err != nil {
		return empty, err
	}
	periodEnd, err := billingExpiryDays(params.At, params.PeriodDays, 1)
	if err != nil {
		return empty, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO billing_subscription_periods(id,subscription_id,user_id,tier,starts_at,ends_at,allowance_usd,remaining_usd,period_number,period_count,created_at,entitlement_id,period_days) VALUES($1,$2,$3,$4,$5,$6,$7::numeric,$7::numeric,1,$8,$5,$9,$10)`, periodID, subscriptionID, params.UserID, params.Tier, params.At, periodEnd, allowance, params.PeriodCount, entitlementID, params.PeriodDays); err != nil {
		return empty, mapDBError("create subscription period", err)
	}
	var planID, planVersion any
	if plan != nil {
		planID, planVersion = plan.ID, plan.Version
	}
	if _, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET enabled=true,name=$2,tier=$3,period_days=$4,model_ids=$5::jsonb,models_initialized=true,allowance_usd=$6::numeric,period_count=$7,current_period_number=1,expires_at=$8,current_period_id=$9,disabled_at=NULL,updated_at=$10,plan_id=$11,plan_version=$12,config_version=nextval('billing_subscription_config_versions') WHERE id=$1`, subscriptionID, params.Name, params.Tier, params.PeriodDays, modelJSON, allowance, params.PeriodCount, timeOrNil(expiresAt), periodID, params.At, planID, planVersion); err != nil {
		return empty, mapDBError("activate billing subscription", err)
	}
	return readBillingSubscriptionStateTx(ctx, tx, params.UserID, subscriptionID, params.At)
}

func billingPlanTotal(price string, count int) (string, error) {
	value, err := billingRat(price)
	if err != nil {
		return "", err
	}
	value.Mul(value, big.NewRat(int64(count), 1))
	total := value.FloatString(decimal.AmountScale)
	if _, err := decimal.ParsePrice(total); err != nil {
		return "", fmt.Errorf("%w: purchase total exceeds supported range", ErrInvalid)
	}
	return total, nil
}

func debitBillingPlanCashTx(ctx context.Context, tx *sql.Tx, userID, total string, at time.Time) (string, error) {
	var balance string
	if err := tx.QueryRowContext(ctx, `SELECT balance_usd::text FROM billing_accounts WHERE user_id=$1`, userID).Scan(&balance); err != nil {
		return "", mapDBError("read purchase balance", err)
	}
	updated, err := billingSubtract(balance, total)
	if err != nil {
		return "", err
	}
	amount, err := billingRat(updated)
	if err != nil {
		return "", err
	}
	if amount.Sign() < 0 {
		return "", &InsufficientFundsError{}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,remaining_usd::text FROM billing_cash_credit_lots WHERE user_id=$1 AND remaining_usd>0 ORDER BY lot_sequence FOR UPDATE`, userID)
	if err != nil {
		return "", mapDBError("lock purchase cash lots", err)
	}
	type cashLot struct {
		id        int64
		remaining string
	}
	var lots []cashLot
	for rows.Next() {
		var lot cashLot
		if err := rows.Scan(&lot.id, &lot.remaining); err != nil {
			_ = rows.Close()
			return "", err
		}
		lots = append(lots, lot)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	needed := total
	for _, lot := range lots {
		if !billingPositive(needed) {
			break
		}
		deduction, err := billingMin(lot.remaining, needed)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE billing_cash_credit_lots SET remaining_usd=remaining_usd-$2::numeric WHERE id=$1`, lot.id, deduction); err != nil {
			return "", mapDBError("debit purchase cash lot", err)
		}
		needed, err = billingSubtract(needed, deduction)
		if err != nil {
			return "", err
		}
	}
	if billingPositive(needed) {
		return "", fmt.Errorf("cash lots do not reconcile with account: %w", ErrConflict)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE billing_accounts SET balance_usd=$2::numeric,updated_at=$3 WHERE user_id=$1`, userID, updated, at); err != nil {
		return "", mapDBError("update purchase balance", err)
	}
	return updated, nil
}

func (s *Store) PurchaseBillingPlan(ctx context.Context, params PurchaseBillingPlanParams) (BillingPlanTransaction, error) {
	if params.PlanID == "" {
		return BillingPlanTransaction{}, fmt.Errorf("%w: plan is required", ErrInvalid)
	}
	if params.Quantity == 0 {
		params.Quantity = 1
	}
	params.SubscriptionConfigVersion = 0 // A purchase creates independent subscriptions.
	return s.transactBillingPlan(ctx, params, "")
}

func (s *Store) RenewBillingSubscription(ctx context.Context, params RenewBillingSubscriptionParams) (BillingPlanTransaction, error) {
	if params.SubscriptionID == "" {
		return BillingPlanTransaction{}, fmt.Errorf("%w: subscription ID is required", ErrInvalid)
	}
	return s.transactBillingPlan(ctx, PurchaseBillingPlanParams{
		BillingWriteParams: params.BillingWriteParams, UserID: params.UserID, PlanVersion: params.PlanVersion,
		SubscriptionConfigVersion: params.SubscriptionConfigVersion, PeriodCount: params.PeriodCount,
		Quantity: 1, AmountUSD: params.AmountUSD, AcknowledgeThirdParty: params.AcknowledgeThirdParty,
		LocalSupplierBases: params.LocalSupplierBases, DiscountRatio: params.DiscountRatio,
	}, params.SubscriptionID)
}

// transactBillingPlan buys or renews a plan. A seller plan also pays its
// seller (see recordPlanSaleTx): both billing accounts are locked in UUID
// order before anything else, and the plan must be on sale. An official plan
// is charged at the official discount the buyer confirmed (order.DiscountRatio,
// empty meaning "1"); a different current discount refuses the transaction.
func (s *Store) transactBillingPlan(ctx context.Context, order PurchaseBillingPlanParams, subscriptionID string) (BillingPlanTransaction, error) {
	var result BillingPlanTransaction
	params := order.BillingWriteParams
	userID, planID := order.UserID, order.PlanID
	count, quantity := order.PeriodCount, order.Quantity
	renew := subscriptionID != ""
	if err := validateBillingWrite(params); err != nil {
		return result, err
	}
	if userID == "" || userID != params.ActorUserID || order.PlanVersion < 1 || order.SubscriptionConfigVersion < 0 || count < 1 || count > 99 || quantity < 1 || quantity > MaxBillingPlanQuantity {
		return result, fmt.Errorf("%w: invalid plan transaction", ErrInvalid)
	}
	if order.DiscountRatio != "" {
		canonical, err := decimal.ParseDiscountRatio(order.DiscountRatio)
		if err != nil {
			return result, fmt.Errorf("%w: invalid discount ratio", ErrInvalid)
		}
		order.DiscountRatio = canonical
	}
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	opType := "plan_purchase"
	if renew {
		opType = "plan_renewal"
	}
	// Preserve the original single-copy fingerprint, including on historical replays.
	fingerprintParts := []string{opType, params.ActorUserID, userID, params.Reason, planID, subscriptionID, strconv.FormatInt(order.PlanVersion, 10), strconv.FormatInt(order.SubscriptionConfigVersion, 10), strconv.Itoa(count)}
	if quantity != 1 {
		fingerprintParts = append(fingerprintParts, "quantity", strconv.Itoa(quantity))
	}
	if order.AmountUSD != "" {
		amount, err := decimal.ParsePositivePrice(order.AmountUSD)
		if err != nil {
			return result, fmt.Errorf("%w: invalid subscription amount", ErrInvalid)
		}
		order.AmountUSD = amount
		fingerprintParts = append(fingerprintParts, "amount_usd", amount)
	}
	if order.DiscountRatio != "" {
		// Only a request that names a ratio changes the fingerprint, so a retry
		// from an older client keeps replaying its original result.
		fingerprintParts = append(fingerprintParts, "discount_ratio", order.DiscountRatio)
	}
	fingerprint := billingOperationFingerprint(fingerprintParts...)
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		market, err := marketplaceSchemaTx(ctx, tx)
		if err != nil {
			return err
		}
		seller := ""
		if market {
			if seller, err = planSellerForTransactionTx(ctx, tx, userID, planID, subscriptionID, renew); err != nil {
				return err
			}
		}
		if err := lockBillingAccountsTx(ctx, tx, userID, seller); err != nil {
			return err
		}
		created, replayID, err := claimBillingOperationTx(ctx, tx, params, opType, userID, fingerprint)
		if err != nil {
			return err
		}
		if !created {
			entry, err := replayBillingLedgerTx(ctx, tx, *replayID)
			if err != nil {
				return err
			}
			var snap billingTransactionSnapshot
			if err := json.Unmarshal(entry.TransactionSnapshot, &snap); err != nil {
				return fmt.Errorf("read plan transaction snapshot: %w", err)
			}
			if snap.Plan == nil || snap.Subscription == nil {
				return fmt.Errorf("plan transaction snapshot missing: %w", ErrConflict)
			}
			if snap.Quantity == 0 {
				// Before quantity was introduced every order covered one subscription.
				snap.Quantity = 1
			}
			if snap.Quantity != quantity || 1+len(snap.AdditionalSubscriptions) != quantity {
				return fmt.Errorf("incomplete plan transaction snapshot: %w", ErrConflict)
			}
			subscriptions := append([]BillingSubscriptionState{*snap.Subscription}, snap.AdditionalSubscriptions...)
			result = BillingPlanTransaction{Plan: *snap.Plan, PeriodCount: snap.PeriodCount, Quantity: snap.Quantity, TotalUSD: snap.TotalUSD, BalanceUSD: snap.BalanceUSD, Subscription: *snap.Subscription, Subscriptions: subscriptions, Ledger: entry, Discount: snap.Discount}
			return nil
		}
		if renew {
			// The account lock stabilizes this lookup; acquire the plan lock before
			// any subscription or lot lock to match purchases and catalog edits.
			var boundID sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT plan_id FROM billing_subscriptions WHERE user_id=$1 AND id=$2`, userID, subscriptionID).Scan(&boundID)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !boundID.Valid) {
				return ErrBillingPlanChanged
			}
			if err != nil {
				return mapDBError("read renewal binding", err)
			}
			planID = boundID.String
		}
		hasChannels, err := billingChannelSchema(ctx, tx)
		if err != nil {
			return err
		}
		// #nosec G202 -- the projection is fixed SQL; the ID is bound.
		plan, err := scanBillingPlanWithChannel(tx.QueryRowContext(ctx, `SELECT `+billingPlanColumnsWithChannel(hasChannels)+` FROM billing_plans WHERE id=$1 FOR SHARE`, planID), hasChannels)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBillingPlanChanged
		}
		if err != nil {
			return mapDBError("lock purchase plan", err)
		}
		if plan.DeletedAt != nil || (!renew && !plan.Active) || plan.Version != order.PlanVersion {
			return ErrBillingPlanChanged
		}
		plan, err = quoteBillingPlanAmount(plan, order.AmountUSD)
		if err != nil {
			return err
		}
		if count < plan.MinPeriodCount {
			return fmt.Errorf("%w: quantity is below the plan minimum", ErrInvalid)
		}
		localOnly := false
		if market {
			state, err := readPlanSaleStateTx(ctx, tx, plan.ID)
			if err != nil {
				return err
			}
			if state.seller != seller {
				return ErrBillingPlanChanged
			}
			if seller != "" {
				switch {
				case seller == userID:
					return ErrSelfPurchase
				case !state.marketplace || state.status != PlanReviewApproved || state.suspended || !state.sellerOK:
					return ErrPlanNotOnSale
				}
				var thirdParty bool
				thirdParty, localOnly, err = planSupplierTypesTx(ctx, tx, plan.ID, order.LocalSupplierBases)
				if err != nil {
					return err
				}
				if thirdParty && !order.AcknowledgeThirdParty {
					return ErrThirdPartyAcknowledgement
				}
			}
		}
		// Only official plans are discounted; a seller plan never reads the
		// setting and pays its seller from the list price.
		unitPrice := plan.PriceUSD
		var discount *PlanDiscountApplied
		if seller == "" {
			official, err := officialPlanDiscountTx(ctx, tx, order.DiscountRatio)
			if err != nil {
				return err
			}
			if official != nil {
				listTotal, err := billingPlanTotal(plan.PriceUSD, count*quantity)
				if err != nil {
					return err
				}
				unitPrice, err = decimal.DiscountedPrice(plan.PriceUSD, official.Ratio)
				if err != nil {
					return fmt.Errorf("%w: discounted plan price is not chargeable", ErrInvalid)
				}
				discount = &PlanDiscountApplied{Ratio: official.Ratio, Revision: official.Revision, UnitPriceUSD: unitPrice, ListTotalUSD: listTotal}
			}
		}
		if !renew {
			// Count the new subscriptions against the plan's limit. Renewals
			// never count.
			purchases, err := countPlanPurchasesTx(ctx, tx, plan.ID, quantity, params.At)
			if err != nil {
				return err
			}
			plan.applyPurchaseState(purchases)
		}
		if renew {
			var currentConfig int64
			if err := tx.QueryRowContext(ctx, `SELECT config_version FROM billing_subscriptions WHERE user_id=$1 AND id=$2 FOR UPDATE`, userID, subscriptionID).Scan(&currentConfig); err != nil {
				return mapDBError("lock renewal subscription", err)
			}
			if currentConfig != order.SubscriptionConfigVersion {
				return ErrBillingPlanChanged
			}
		}
		subscriptions := make([]BillingSubscriptionState, 0, quantity)
		if renew {
			// Advance natural period boundaries before checking renewal. A renewal
			// does not refill the current period or change its immutable snapshot.
			if _, err := rollBillingSubscriptionsTx(ctx, tx, userID, params.At); err != nil {
				return err
			}
			subscription, err := readBillingSubscriptionStateTx(ctx, tx, userID, subscriptionID, params.At)
			if err != nil {
				return err
			}
			if !subscription.CanRenew || subscription.Plan.ID != plan.ID {
				return ErrBillingPlanChanged
			}
			if subscription.PeriodCount > math.MaxInt32-count {
				return fmt.Errorf("%w: subscription period count exceeds supported range", ErrInvalid)
			}
			_, expiry, err := insertBillingEntitlementTx(ctx, tx, userID, subscription.ID, *subscription.ExpiresAt, plan.Tier, plan.PeriodDays, count, subscription.PeriodCount+1, plan.AllowanceUSD, plan.ModelIDs, &plan, params.At)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET period_count=period_count+$2,expires_at=$3,updated_at=$4,plan_version=$5,config_version=nextval('billing_subscription_config_versions') WHERE id=$1`, subscription.ID, count, expiry, params.At, plan.Version); err != nil {
				return mapDBError("extend plan subscription", err)
			}
			subscription, err = readBillingSubscriptionStateTx(ctx, tx, userID, subscriptionID, params.At)
			if err != nil {
				return err
			}
			subscriptions = append(subscriptions, subscription)
		} else if _, err := billingExpiryDays(params.At, plan.PeriodDays, count); err != nil {
			return err
		}
		total, err := billingPlanTotal(unitPrice, count*quantity)
		if err != nil {
			return err
		}
		balance, err := debitBillingPlanCashTx(ctx, tx, userID, total, params.At)
		if err != nil {
			return err
		}
		if !renew {
			open := PutSubscriptionParams{BillingWriteParams: params, UserID: userID, Name: plan.Name, Tier: plan.Tier, PeriodDays: plan.PeriodDays, ModelIDs: plan.ModelIDs, AllowanceUSD: plan.AllowanceUSD, PeriodCount: count}
			for range quantity {
				subscription, err := reopenBillingSubscriptionTx(ctx, tx, open, plan.AllowanceUSD, &plan)
				if err != nil {
					return err
				}
				subscriptions = append(subscriptions, subscription)
			}
		}
		first := subscriptions[0]
		snapshot, err := json.Marshal(billingTransactionSnapshot{Plan: &plan, PeriodCount: count, Quantity: quantity, TotalUSD: total, BalanceUSD: balance, Subscription: &first, AdditionalSubscriptions: subscriptions[1:], Discount: discount})
		if err != nil {
			return err
		}
		entry, err := scanBillingLedgerEntry(tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries (user_id,operation_id,entry_type,amount_usd,cash_delta_usd,balance_after_usd,subscription_tier,subscription_period_id,reason,actor_user_id,created_at,transaction_snapshot) VALUES ($1,$2,$3,$4::numeric,-$4::numeric,$5::numeric,$6,$7,$8,$9,$10,$11) RETURNING `+billingLedgerColumns, userID, params.OperationID, opType, total, balance, plan.Tier, first.PeriodID, params.Reason, params.ActorUserID, params.At, snapshot))
		if err != nil {
			return mapDBError("record plan transaction ledger", err)
		}
		if err := finishBillingOperationTx(ctx, tx, params.OperationID, entry.ID); err != nil {
			return err
		}
		if seller != "" {
			kind := "purchase"
			if renew {
				kind = "renewal"
			}
			if _, err := recordPlanSaleTx(ctx, tx, params, plan, seller, userID, first.ID, kind, count, quantity, total, entry.ID, localOnly); err != nil {
				return err
			}
			// The consent given here lets the seller's API key suppliers serve
			// each purchased subscription until the buyer withdraws it (migration 0056).
			if order.AcknowledgeThirdParty {
				ids := make([]string, len(subscriptions))
				for i, sub := range subscriptions {
					ids[i] = sub.ID
				}
				if _, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET third_party_acknowledged_at=COALESCE(third_party_acknowledged_at,$2)
					WHERE id=ANY($1::uuid[])`, ids, params.At); err != nil {
					return mapDBError("record third-party consent", err)
				}
			}
		}
		metadata := map[string]any{"operation_id": params.OperationID, "plan": billingPlanAuditMetadata(plan), "period_count": count, "quantity": quantity, "total_usd": total}
		if discount != nil {
			metadata["discount"] = map[string]any{"ratio": discount.Ratio, "revision": discount.Revision,
				"unit_price_usd": discount.UnitPriceUSD, "list_total_usd": discount.ListTotalUSD}
		}
		if err := appendBillingAuditTx(ctx, tx, params, "billing."+opType, "subscription", first.ID, metadata); err != nil {
			return err
		}
		result = BillingPlanTransaction{Plan: plan, PeriodCount: count, Quantity: quantity, TotalUSD: total, BalanceUSD: balance, Subscription: first, Subscriptions: subscriptions, Ledger: entry, Discount: discount}
		return nil
	})
	return result, err
}
