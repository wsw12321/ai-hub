package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

var (
	ErrBillingRefundQuoteChanged = fmt.Errorf("billing refund quote changed: %w", ErrConflict)
	ErrBillingRefundIneligible   = fmt.Errorf("subscription is not eligible for a refund: %w", ErrConflict)
	ErrBillingRefundPendingUsage = fmt.Errorf("subscription has pending usage: %w", ErrConflict)
)

const (
	refundNotEligible = "not_refundable"
	refundMinimum     = "minimum_period_count"
	refundPending     = "pending_usage"
)

type BillingSubscriptionRefundQuote struct {
	SubscriptionID            string `json:"subscription_id"`
	QuoteToken                string `json:"quote_token"`
	PeriodCount               int    `json:"period_count"`
	MinPeriodCount            int    `json:"min_period_count"`
	AmountUSD                 string `json:"amount_usd"`
	CurrentPeriodRefundTenths int    `json:"current_period_refund_tenths"`
	FuturePeriodCount         int    `json:"future_period_count"`
	Eligible                  bool   `json:"eligible"`
	IneligibleReason          string `json:"ineligible_reason,omitempty"`
}

type RefundBillingSubscriptionParams struct {
	BillingWriteParams
	UserID, SubscriptionID, QuoteToken string
}

type BillingSubscriptionRefund struct {
	Quote        BillingSubscriptionRefundQuote `json:"quote"`
	BalanceUSD   string                         `json:"balance_usd"`
	Subscription BillingSubscriptionState       `json:"subscription"`
	Ledger       BillingLedgerEntry             `json:"ledger"`
}

type refundSubscriptionPeriod struct {
	id, entitlementID, tier string
	number, count           int
	configVersion           int64
	startsAt, endsAt        time.Time
	enabled, unused, bound  bool
}

type refundEntitlement struct {
	id, sellerID, buyerAmount, sellerAmount string
	periodCount                             int
}

type billingRefundCalculation struct {
	quote        BillingSubscriptionRefundQuote
	period       refundSubscriptionPeriod
	entitlements []refundEntitlement
}

func billingRefundSchemaTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var present bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute
		WHERE attrelid=to_regclass('billing_subscription_entitlements')
		AND attname='purchase_ledger_entry_id' AND NOT attisdropped)`).Scan(&present)
	return present, mapDBError("check billing refund schema", err)
}

func recordBillingEntitlementPurchaseTx(ctx context.Context, tx *sql.Tx, entitlementID string, ledgerID int64, minimum int, total, seller, sellerNet string) error {
	result, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements
		SET purchase_ledger_entry_id=$2,purchased_usd=$3::numeric,min_period_count=$4,
			seller_user_id=NULLIF($5,'')::uuid,seller_net_usd=NULLIF($6,'')::numeric
		WHERE id=$1`, entitlementID, ledgerID, total, minimum, seller, sellerNet)
	if err != nil {
		return mapDBError("record billing entitlement purchase", err)
	}
	return requireAffected("record billing entitlement purchase", result)
}

func billingPeriodRefundTenths(start, end, at time.Time) int {
	if at.Before(start) || !at.Before(end) {
		return 0
	}
	duration := end.Sub(start)
	elapsed := at.Sub(start)
	if elapsed <= duration/10 {
		return 10
	}
	return int((end.Sub(at) * 10) / duration)
}

// A USD amount is truncated to the ledger's exact scale after applying the
// fraction. Cumulative seller reversals distribute fractional ledger units
// across refunds and reverse exactly the original net if every cycle is refunded.
func prorateBillingRefund(amount string, numerator, denominator int) (string, error) {
	total, err := billingRat(amount)
	if err != nil {
		return "", err
	}
	if numerator < 0 || denominator < 1 || numerator > denominator || total.Sign() < 0 {
		return "", fmt.Errorf("invalid refund fraction: %w", ErrConflict)
	}
	total.Mul(total, big.NewRat(int64(numerator), int64(denominator)))
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(decimal.AmountScale), nil)
	total.Mul(total, new(big.Rat).SetInt(scale))
	units := new(big.Int).Quo(total.Num(), total.Denom())
	return new(big.Rat).SetFrac(units, scale).FloatString(decimal.AmountScale), nil
}

func (s *Store) QuoteBillingSubscriptionRefund(ctx context.Context, userID, subscriptionID string, at time.Time) (BillingSubscriptionRefundQuote, error) {
	if !validUUIDText(userID) || !validUUIDText(subscriptionID) {
		return BillingSubscriptionRefundQuote{}, fmt.Errorf("invalid subscription refund: %w", ErrInvalid)
	}
	at = normalizedBillingTime(at, s.now)
	var quote BillingSubscriptionRefundQuote
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockBillingAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		calculation, err := calculateBillingSubscriptionRefundTx(ctx, tx, userID, subscriptionID, at)
		quote = calculation.quote
		return err
	})
	return quote, err
}

// Caller holds the buyer's billing account lock, which serializes this read
// with admission, settlement, period rollover, and subscription writes.
func calculateBillingSubscriptionRefundTx(ctx context.Context, tx *sql.Tx, userID, subscriptionID string, at time.Time) (billingRefundCalculation, error) {
	result := billingRefundCalculation{quote: BillingSubscriptionRefundQuote{
		SubscriptionID: subscriptionID, AmountUSD: "0.000000000000", IneligibleReason: refundNotEligible,
	}}
	if _, err := rollBillingSubscriptionsTx(ctx, tx, userID, at); err != nil {
		return result, err
	}
	var periodID, entitlementID, tier, closeReason sql.NullString
	var startsAt, endsAt, expiresAt, closedAt sql.NullTime
	period := &result.period
	err := tx.QueryRowContext(ctx, `SELECT s.enabled,s.expires_at,s.period_count,s.current_period_number,
		s.config_version,p.id,p.entitlement_id,p.tier,p.starts_at,p.ends_at,p.closed_at,p.close_reason,
		COALESCE(p.remaining_usd=p.allowance_usd,false)
		FROM billing_subscriptions s LEFT JOIN billing_subscription_periods p ON p.id=s.current_period_id
		WHERE s.user_id=$1 AND s.id=$2`, userID, subscriptionID).Scan(&period.enabled, &expiresAt,
		&period.count, &period.number, &period.configVersion, &periodID, &entitlementID, &tier,
		&startsAt, &endsAt, &closedAt, &closeReason, &period.unused)
	if err != nil {
		return result, mapDBError("read subscription for refund", err)
	}
	if !periodID.Valid || !entitlementID.Valid || !expiresAt.Valid || !expiresAt.Time.After(at) ||
		!startsAt.Valid || !endsAt.Valid || at.Before(startsAt.Time) || period.count < period.number {
		return result, nil
	}
	period.id, period.entitlementID, period.tier = periodID.String, entitlementID.String, tier.String
	period.startsAt, period.endsAt, period.bound = startsAt.Time, endsAt.Time, true
	if period.enabled {
		if closedAt.Valid {
			return result, nil
		}
	} else {
		if closeReason.String != "disabled" || !closedAt.Valid || closedAt.Time.After(at) {
			return result, nil
		}
		if !endsAt.Time.After(at) {
			active, err := period.readDisabledCycle(ctx, tx, subscriptionID, closedAt.Time, at)
			if err != nil || !active {
				return result, err
			}
		}
	}
	if err := result.addEntitlements(ctx, tx, subscriptionID, at); err != nil {
		return result, err
	}
	quote := &result.quote
	if quote.FuturePeriodCount != period.count-period.number || !billingPositive(quote.AmountUSD) {
		return result, nil
	}
	if quote.PeriodCount < quote.MinPeriodCount {
		quote.IneligibleReason = refundMinimum
		return result, nil
	}
	if quote.CurrentPeriodRefundTenths > 0 && period.bound {
		pending, err := billingRefundPendingUsageTx(ctx, tx, userID, period.id)
		if err != nil {
			return result, err
		}
		if pending {
			quote.IneligibleReason = refundPending
			return result, nil
		}
	}
	quote.IneligibleReason, quote.Eligible = "", true
	fingerprint := []string{userID, subscriptionID, strconv.FormatInt(period.configVersion, 10), period.id, strconv.Itoa(period.number),
		strconv.Itoa(quote.CurrentPeriodRefundTenths), strconv.Itoa(quote.MinPeriodCount)}
	for _, entitlement := range result.entitlements {
		fingerprint = append(fingerprint, entitlement.id, strconv.Itoa(entitlement.periodCount),
			entitlement.buyerAmount, entitlement.sellerID, entitlement.sellerAmount)
	}
	quote.QuoteToken = hex.EncodeToString(billingOperationFingerprint(fingerprint...))
	return result, nil
}

// Disabled subscriptions no longer roll. A later cycle can be considered
// unused when its paid dates prove it starts after the recorded disable time.
func (p *refundSubscriptionPeriod) readDisabledCycle(ctx context.Context, tx *sql.Tx, subscriptionID string, disabledAt, at time.Time) (bool, error) {
	var entitlementID string
	var start time.Time
	var days, first int
	err := tx.QueryRowContext(ctx, `SELECT id,starts_at,period_days,first_period_number
		FROM billing_subscription_entitlements WHERE subscription_id=$1 AND superseded_at IS NULL
		AND starts_at<=$2 AND ends_at>$2 ORDER BY starts_at DESC LIMIT 1`, subscriptionID, at).
		Scan(&entitlementID, &start, &days, &first)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, mapDBError("read disabled subscription paid cycle", err)
	}
	seconds := at.Unix() - start.Unix()
	if at.Nanosecond() < start.Nanosecond() {
		seconds--
	}
	elapsed := int(seconds / (int64(days) * 86400))
	if elapsed > 0 {
		start, err = billingExpiryDays(start, days, elapsed)
		if err != nil {
			return false, err
		}
	}
	end, err := billingExpiryDays(start, days, 1)
	if err != nil {
		return false, err
	}
	if start.Before(disabledAt) || first+elapsed <= p.number || first+elapsed > p.count {
		return false, nil
	}
	p.entitlementID, p.number = entitlementID, first+elapsed
	p.startsAt, p.endsAt, p.unused, p.bound = start, end, true, false
	return true, nil
}

func (result *billingRefundCalculation) addEntitlements(ctx context.Context, tx *sql.Tx, subscriptionID string, at time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,first_period_number,period_count,refunded_periods,
		purchased_usd::text,min_period_count,seller_user_id,seller_net_usd::text,
		seller_refunded_usd::text
		FROM billing_subscription_entitlements
		WHERE subscription_id=$1 AND superseded_at IS NULL AND ends_at>$2
		ORDER BY starts_at,id`, subscriptionID, at)
	if err != nil {
		return mapDBError("read purchased subscription entitlements", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, sellerRefunded string
		var first, count, refunded int
		var minimum sql.NullInt64
		var purchased, sellerID, sellerNet sql.NullString
		if err := rows.Scan(&id, &first, &count, &refunded, &purchased,
			&minimum, &sellerID, &sellerNet, &sellerRefunded); err != nil {
			return err
		}
		period := result.period
		futureCount := max(0, first+count-refunded-max(first, period.number+1))
		currentTenths := 0
		if id == period.entitlementID && period.unused {
			currentTenths = billingPeriodRefundTenths(period.startsAt, period.endsAt, at)
		}
		refundCount := futureCount
		if currentTenths > 0 {
			refundCount++
		}
		if refundCount == 0 {
			continue
		}
		if !purchased.Valid || !minimum.Valid || sellerID.Valid != sellerNet.Valid {
			// A complete upcoming schedule is needed before we can safely
			// withdraw any of it. Older grants may lack purchase provenance.
			result.quote = BillingSubscriptionRefundQuote{
				SubscriptionID: subscriptionID, AmountUSD: "0.000000000000", IneligibleReason: refundNotEligible,
			}
			return rows.Err()
		}
		entitlement := refundEntitlement{id: id, sellerID: sellerID.String, periodCount: refundCount}
		entitlement.buyerAmount, err = prorateBillingRefund(purchased.String, futureCount*10+currentTenths, count*10)
		if err != nil {
			return err
		}
		entitlement.sellerAmount = "0.000000000000"
		if sellerNet.Valid {
			cumulative, err := prorateBillingRefund(sellerNet.String, refunded+refundCount, count)
			if err != nil {
				return err
			}
			entitlement.sellerAmount, err = billingSubtract(cumulative, sellerRefunded)
			if err != nil {
				return err
			}
		}
		quote := &result.quote
		quote.PeriodCount += refundCount
		quote.FuturePeriodCount += futureCount
		quote.CurrentPeriodRefundTenths += currentTenths
		quote.MinPeriodCount = max(quote.MinPeriodCount, int(minimum.Int64))
		quote.AmountUSD, err = billingAdd(quote.AmountUSD, entitlement.buyerAmount)
		if err != nil {
			return err
		}
		result.entitlements = append(result.entitlements, entitlement)
	}
	return mapDBError("read purchased subscription entitlements", rows.Err())
}

func billingRefundPendingUsageTx(ctx context.Context, tx *sql.Tx, userID, periodID string) (bool, error) {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM billing_reservations b
		WHERE b.user_id=$1 AND b.state='reserved' AND $2::uuid IN (b.day_period_id,b.week_period_id,b.month_period_id)
		UNION ALL SELECT 1 FROM billing_reservation_sources f JOIN billing_reservations b USING(request_id)
		WHERE f.user_id=$1 AND f.subscription_period_id=$2 AND b.state='reserved'
		UNION ALL SELECT 1 FROM billing_reservation_layers f JOIN billing_reservations b USING(request_id)
		WHERE f.user_id=$1 AND f.subscription_period_id=$2 AND b.state='reserved')`, userID, periodID).Scan(&pending)
	return pending, mapDBError("check pending refunded subscription usage", err)
}

func (s *Store) RefundBillingSubscription(ctx context.Context, params RefundBillingSubscriptionParams) (BillingSubscriptionRefund, error) {
	var result BillingSubscriptionRefund
	quoteToken, err := hex.DecodeString(params.QuoteToken)
	if !validUUIDText(params.UserID) || params.UserID != params.ActorUserID || !validUUIDText(params.SubscriptionID) ||
		err != nil || len(quoteToken) != 32 {
		return result, fmt.Errorf("invalid subscription refund: %w", ErrInvalid)
	}
	if err := validateBillingWrite(params.BillingWriteParams); err != nil {
		return result, err
	}
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	fingerprint := billingOperationFingerprint("plan_refund", params.UserID, params.SubscriptionID, params.QuoteToken, params.Reason)
	err = s.withTx(ctx, nil, func(tx *sql.Tx) error {
		var seller sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT p.seller_user_id FROM billing_subscriptions s
			LEFT JOIN billing_plans p ON p.id=s.source_plan_id WHERE s.user_id=$1 AND s.id=$2`, params.UserID, params.SubscriptionID).Scan(&seller)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return mapDBError("read seller for subscription refund", err)
		}
		if err := lockBillingAccountsTx(ctx, tx, params.UserID, seller.String); err != nil {
			return err
		}
		created, replayID, err := claimBillingOperationTx(ctx, tx, params.BillingWriteParams, "plan_refund", params.UserID, fingerprint)
		if err != nil {
			return err
		}
		if !created {
			entry, err := replayBillingLedgerTx(ctx, tx, *replayID)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(entry.TransactionSnapshot, &result); err != nil {
				return fmt.Errorf("read subscription refund snapshot: %w", err)
			}
			result.Ledger = entry
			return nil
		}
		calculation, err := calculateBillingSubscriptionRefundTx(ctx, tx, params.UserID, params.SubscriptionID, params.At)
		if err != nil {
			return err
		}
		switch {
		case calculation.quote.IneligibleReason == refundPending:
			return ErrBillingRefundPendingUsage
		case !calculation.quote.Eligible:
			return ErrBillingRefundIneligible
		case calculation.quote.QuoteToken != params.QuoteToken:
			return ErrBillingRefundQuoteChanged
		}
		result, err = applyBillingSubscriptionRefundTx(ctx, tx, params, calculation, seller.String)
		return err
	})
	return result, err
}

func applyBillingSubscriptionRefundTx(ctx context.Context, tx *sql.Tx, params RefundBillingSubscriptionParams, calculation billingRefundCalculation, seller string) (BillingSubscriptionRefund, error) {
	result := BillingSubscriptionRefund{Quote: calculation.quote}
	period := calculation.period
	cancelCurrent := calculation.quote.CurrentPeriodRefundTenths > 0
	sellerTotal := "0.000000000000"
	for _, entitlement := range calculation.entitlements {
		if entitlement.sellerID != seller {
			return result, fmt.Errorf("subscription refund seller changed: %w", ErrConflict)
		}
		var err error
		sellerTotal, err = billingAdd(sellerTotal, entitlement.sellerAmount)
		if err != nil {
			return result, err
		}
		retire := cancelCurrent || entitlement.id != period.entitlementID
		if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements SET
			refunded_periods=refunded_periods+$2,refunded_usd=refunded_usd+$3::numeric,
			seller_refunded_usd=seller_refunded_usd+$4::numeric,
			superseded_at=CASE WHEN $5 THEN $6 ELSE superseded_at END,
			ends_at=CASE WHEN $5 THEN ends_at ELSE $7 END
			WHERE id=$1`, entitlement.id, entitlement.periodCount, entitlement.buyerAmount,
			entitlement.sellerAmount, retire, params.At, period.endsAt); err != nil {
			return result, mapDBError("withdraw refunded subscription entitlement", err)
		}
	}
	if cancelCurrent && period.enabled {
		if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_periods SET closed_at=$2,close_reason='refunded'
			WHERE id=$1 AND closed_at IS NULL`, period.id, params.At); err != nil {
			return result, mapDBError("close refunded subscription period", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET
		enabled=enabled AND NOT $2,disabled_at=CASE WHEN enabled AND $2 THEN $3::timestamptz ELSE disabled_at END,
		expires_at=CASE WHEN $2 THEN $3::timestamptz ELSE $4 END,period_count=$5,
		config_version=nextval('billing_subscription_config_versions'),updated_at=$3
		WHERE id=$1`, params.SubscriptionID, cancelCurrent, params.At, period.endsAt, period.number); err != nil {
		return result, mapDBError("update subscription after refund", err)
	}
	subscription, err := readBillingSubscriptionStateTx(ctx, tx, params.UserID, params.SubscriptionID, params.At)
	if err != nil {
		return result, err
	}
	credit, err := creditBillingCashTx(ctx, tx, params.UserID, calculation.quote.AmountUSD, params.At)
	if err != nil {
		return result, err
	}
	result.Subscription, result.BalanceUSD = subscription, credit.BalanceUSD
	snapshot, err := json.Marshal(map[string]any{
		"quote": result.Quote, "balance_usd": result.BalanceUSD, "subscription": result.Subscription,
	})
	if err != nil {
		return result, err
	}
	entry, err := scanBillingLedgerEntry(tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries
		(user_id,operation_id,entry_type,amount_usd,cash_delta_usd,balance_after_usd,subscription_tier,
			subscription_period_id,reason,actor_user_id,created_at,transaction_snapshot)
		VALUES($1,$2,'plan_refund',$3::numeric,$3::numeric,$4::numeric,$5,$6,$7,$1,$8,$9)
		RETURNING `+billingLedgerColumns, params.UserID, params.OperationID, calculation.quote.AmountUSD,
		result.BalanceUSD, period.tier, period.id, params.Reason, params.At, snapshot))
	if err != nil {
		return result, mapDBError("record subscription refund", err)
	}
	if err := credit.recordLot(ctx, tx, entry.ID); err != nil {
		return result, err
	}
	result.Ledger = entry
	if billingPositive(sellerTotal) {
		balance, err := debitBillingCashTx(ctx, tx, seller, sellerTotal, params.At)
		if err != nil {
			return result, err
		}
		// Sellers can read this ledger entry. Keep the buyer's identity private.
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_ledger_entries
			(user_id,entry_type,amount_usd,cash_delta_usd,balance_after_usd,reason,created_at)
			VALUES($1,'plan_sale_refund',$2::numeric,-$2::numeric,$3::numeric,'套餐退款扣回销售收入',$4)`,
			seller, sellerTotal, balance, params.At); err != nil {
			return result, mapDBError("record refunded seller income", err)
		}
	}
	if err := finishBillingOperationTx(ctx, tx, params.OperationID, entry.ID); err != nil {
		return result, err
	}
	return result, appendBillingAuditTx(ctx, tx, params.BillingWriteParams, "billing.plan_refund", "subscription",
		params.SubscriptionID, map[string]any{"operation_id": params.OperationID, "period_count": calculation.quote.PeriodCount,
			"amount_usd": calculation.quote.AmountUSD, "seller_net_reversed_usd": sellerTotal})
}
