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
	ErrBillingRefundUnavailable  = fmt.Errorf("no refundable subscription periods: %w", ErrConflict)
	ErrBillingRefundPendingUsage = fmt.Errorf("subscription period has pending usage: %w", ErrConflict)
	ErrBillingRefundChanged      = fmt.Errorf("subscription refund quotation changed: %w", ErrConflict)
)

// BillingRefundPeriod describes consecutive periods with the same refund ratio.
type BillingRefundPeriod struct {
	EntitlementID     string    `json:"entitlement_id"`
	FirstPeriodNumber int       `json:"first_period_number"`
	PeriodCount       int       `json:"period_count"`
	StartsAt          time.Time `json:"starts_at"`
	EndsAt            time.Time `json:"ends_at"`
	Ratio             string    `json:"ratio"`
	AmountUSD         string    `json:"amount_usd"`
}

type BillingRefundQuote struct {
	SubscriptionID string                `json:"subscription_id"`
	ConfigVersion  int64                 `json:"config_version"`
	QuoteToken     string                `json:"quote_token"`
	AmountUSD      string                `json:"amount_usd"`
	PeriodCount    int                   `json:"period_count"`
	Periods        []BillingRefundPeriod `json:"periods"`
	ExpiresAt      *time.Time            `json:"expires_at,omitempty"`
}

type RefundBillingSubscriptionParams struct {
	BillingWriteParams
	UserID, SubscriptionID, QuoteToken string
}

type BillingRefundResult struct {
	BillingRefundQuote
	Subscription BillingSubscriptionState `json:"subscription"`
	BalanceUSD   string                   `json:"balance_usd"`
	Ledger       BillingLedgerEntry       `json:"ledger"`
}

type refundEntitlement struct {
	id, operationID, sellerID string
	saleID                    sql.NullInt64
	start                     time.Time
	first, count, days        int
	purchaseCount             int
	paidUnit, sellerUnit      string
	sellerExtraPeriods        int
}

type refundItem struct {
	entitlement                 refundEntitlement
	first, count                int
	buyerRefund, sellerClawback string
	start                       time.Time
}

func billingRefundSchemaTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var present bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass('billing_subscription_refunds') IS NOT NULL`).Scan(&present)
	return present, mapDBError("check billing refund schema", err)
}

// Split the exact sale income into per-period amounts at the ledger scale. Any
// indivisible units are assigned to the earliest periods in purchase-copy order.
func splitSellerIncome(net string, count, quantity, copyIndex int) (string, int, error) {
	if count < 1 || quantity < 1 || copyIndex < 0 || copyIndex >= quantity {
		return "", 0, ErrInvalid
	}
	value, err := billingRat(net)
	if err != nil {
		return "", 0, err
	}
	units := new(big.Rat).Mul(value, big.NewRat(1_000_000_000_000, 1))
	if !units.IsInt() || units.Sign() < 0 {
		return "", 0, ErrInvalid
	}
	unit, extra := new(big.Int), new(big.Int)
	unit.QuoRem(units.Num(), big.NewInt(int64(count*quantity)), extra)
	extraPeriods := int(extra.Int64()) - copyIndex*count
	extraPeriods = max(0, min(count, extraPeriods))
	return new(big.Rat).SetFrac(unit, big.NewInt(1_000_000_000_000)).FloatString(decimal.AmountScale), extraPeriods, nil
}

func recordEntitlementPurchaseTx(ctx context.Context, tx *sql.Tx, params BillingWriteParams, entitlementIDs []string, count int, paidUnit, sellerID string, sale *MarketplaceSale) error {
	present, err := billingRefundSchemaTx(ctx, tx)
	if err != nil || !present {
		return err
	}
	var saleID, seller, sellerUnit, extraPeriods any
	if sale != nil {
		saleID, seller = sale.ID, sellerID
	}
	for index, id := range entitlementIDs {
		if sale != nil {
			unit, extra, err := splitSellerIncome(sale.NetUSD, count, len(entitlementIDs), index)
			if err != nil {
				return err
			}
			sellerUnit, extraPeriods = unit, extra
		}
		result, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements
			SET purchase_operation_id=$2,purchase_period_count=$3,paid_unit_usd=$4::numeric,
				purchase_sale_id=$5,purchase_seller_user_id=$6,seller_net_unit_usd=$7::numeric,seller_net_extra_periods=$8
			WHERE id=$1 AND purchase_operation_id IS NULL`, id, params.OperationID, count, paidUnit, saleID, seller, sellerUnit, extraPeriods)
		if err != nil {
			return mapDBError("snapshot purchase refund amount", err)
		}
		if err := requireAffected("snapshot purchase refund amount", result); err != nil {
			return err
		}
	}
	return nil
}

func subscriptionRefundTenths(start, end, at time.Time) int {
	if at.Before(start) {
		return 10
	}
	if !at.Before(end) {
		return 0
	}
	duration := end.Sub(start)
	elapsed := at.Sub(start)
	if elapsed <= duration/10 {
		return 10
	}
	// A period is at most 3650 days, so this multiplication fits Duration.
	return int((duration - elapsed) * 10 / duration)
}

func proratedRefundAmount(unit string, tenths, count int) (string, error) {
	value, err := billingRat(unit)
	if err != nil {
		return "", err
	}
	value.Mul(value, big.NewRat(int64(tenths)*int64(count), 10))
	scaled := value.Mul(value, big.NewRat(1_000_000_000_000, 1))
	units := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	return new(big.Rat).SetFrac(units, big.NewInt(1_000_000_000_000)).FloatString(decimal.AmountScale), nil
}

func refundPeriodStart(e refundEntitlement, number int) (time.Time, error) {
	if number == e.first {
		return e.start, nil
	}
	return billingExpiryDays(e.start, e.days, number-e.first)
}

func readRefundEntitlementsTx(ctx context.Context, tx *sql.Tx, subscriptionID string, currentNumber int) ([]refundEntitlement, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id::text,starts_at,first_period_number,period_count,period_days,
		COALESCE(purchase_operation_id::text,''),purchase_sale_id,COALESCE(purchase_seller_user_id::text,''),
		COALESCE(purchase_period_count,0),COALESCE(paid_unit_usd::text,''),
		COALESCE(seller_net_unit_usd::text,''),COALESCE(seller_net_extra_periods,0)
		FROM billing_subscription_entitlements
		WHERE subscription_id=$1 AND superseded_at IS NULL AND period_count>0
		AND first_period_number::bigint+period_count>$2 ORDER BY first_period_number FOR UPDATE`,
		subscriptionID, currentNumber)
	if err != nil {
		return nil, mapDBError("read refund entitlements", err)
	}
	defer rows.Close()
	var entitlements []refundEntitlement
	for rows.Next() {
		var e refundEntitlement
		if err := rows.Scan(&e.id, &e.start, &e.first, &e.count, &e.days, &e.operationID, &e.saleID, &e.sellerID, &e.purchaseCount, &e.paidUnit, &e.sellerUnit, &e.sellerExtraPeriods); err != nil {
			return nil, mapDBError("scan refund entitlement", err)
		}
		entitlements = append(entitlements, e)
	}
	return entitlements, rows.Err()
}

func validRefundPurchase(e refundEntitlement, seller string) bool {
	if e.operationID == "" || e.purchaseCount < e.count || !billingPositive(e.paidUnit) || e.sellerID != seller {
		return false
	}
	if seller == "" {
		return !e.saleID.Valid && e.sellerUnit == "" && e.sellerExtraPeriods == 0
	}
	net, err := billingRat(e.sellerUnit)
	return e.saleID.Valid && err == nil && net.Sign() >= 0 && e.sellerExtraPeriods >= 0 && e.sellerExtraPeriods <= e.purchaseCount
}

func pendingRefundPeriodUsageTx(ctx context.Context, tx *sql.Tx, periodID string) (bool, error) {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM billing_reservations WHERE state='reserved' AND $1::uuid IN (day_period_id,week_period_id,month_period_id)
		UNION ALL
		SELECT 1 FROM billing_reservation_sources s JOIN billing_reservations r USING(request_id)
		WHERE s.subscription_period_id=$1 AND r.state='reserved'
		UNION ALL
		SELECT 1 FROM billing_reservation_layers l JOIN billing_reservations r USING(request_id)
		WHERE l.subscription_period_id=$1 AND r.state='reserved'
	)`, periodID).Scan(&pending)
	return pending, mapDBError("check refundable period pending usage", err)
}

func refundSellerTx(ctx context.Context, tx *sql.Tx, userID, subscriptionID string) (string, error) {
	var seller string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.seller_user_id::text,'') FROM billing_subscriptions s
		LEFT JOIN billing_plans p ON p.id=s.source_plan_id WHERE s.user_id=$1 AND s.id=$2`, userID, subscriptionID).Scan(&seller)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return seller, mapDBError("read refund subscription seller", err)
}

func (s *Store) QuoteBillingSubscriptionRefund(ctx context.Context, userID, subscriptionID string, at time.Time) (BillingRefundQuote, error) {
	var quote BillingRefundQuote
	if !validUUIDText(userID) || !validUUIDText(subscriptionID) {
		return quote, ErrInvalid
	}
	at = normalizedBillingTime(at, s.now)
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockBillingAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		seller, err := refundSellerTx(ctx, tx, userID, subscriptionID)
		if err != nil {
			return err
		}
		quote, _, _, err = quoteBillingRefundTx(ctx, tx, userID, subscriptionID, seller, at)
		return err
	})
	return quote, err
}

func quoteBillingRefundTx(ctx context.Context, tx *sql.Tx, userID, subscriptionID, seller string, at time.Time) (BillingRefundQuote, []refundItem, BillingSubscriptionState, error) {
	var quote BillingRefundQuote
	var state BillingSubscriptionState
	if _, err := rollBillingSubscriptionsTx(ctx, tx, userID, at); err != nil {
		return quote, nil, state, err
	}
	state, err := readBillingSubscriptionStateTx(ctx, tx, userID, subscriptionID, at)
	if err != nil {
		return quote, nil, state, err
	}
	if !state.Enabled || state.ExpiresAt == nil || state.PeriodID == nil || state.PeriodStartsAt == nil || state.PeriodEndsAt == nil ||
		at.Before(*state.PeriodStartsAt) || !at.Before(*state.PeriodEndsAt) {
		return quote, nil, state, ErrBillingRefundUnavailable
	}
	entitlements, err := readRefundEntitlementsTx(ctx, tx, subscriptionID, state.CurrentPeriodNumber)
	if err != nil {
		return quote, nil, state, err
	}
	if len(entitlements) == 0 || entitlements[0].first > state.CurrentPeriodNumber {
		return quote, nil, state, ErrBillingRefundUnavailable
	}
	currentNumber := int64(state.CurrentPeriodNumber)
	refundFirst := int64(state.PeriodCount) + 1
	purchaseIndex := len(entitlements)
	// Only a continuous tail can be removed from the scheduled periods. A
	// historical entitlement with missing evidence can stay in the retained
	// prefix even when later renewals have a provable price.
	for index := len(entitlements) - 1; index >= 0; index-- {
		e := entitlements[index]
		if int64(e.first)+int64(e.count) != refundFirst || !validRefundPurchase(e, seller) {
			break
		}
		refundFirst = max(currentNumber+1, int64(e.first))
		purchaseIndex = index
	}
	currentTenths := subscriptionRefundTenths(*state.PeriodStartsAt, *state.PeriodEndsAt, at)
	if purchaseIndex == 0 && state.RemainingUSD == state.AllowanceUSD && currentTenths > 0 {
		currentAmount, err := proratedRefundAmount(entitlements[0].paidUnit, currentTenths, 1)
		if err != nil {
			return quote, nil, state, err
		}
		if billingPositive(currentAmount) {
			pending, err := pendingRefundPeriodUsageTx(ctx, tx, *state.PeriodID)
			if err != nil {
				return quote, nil, state, err
			}
			if pending {
				return quote, nil, state, ErrBillingRefundPendingUsage
			}
			refundFirst = currentNumber
		}
	}
	if refundFirst > int64(state.PeriodCount) {
		return quote, nil, state, ErrBillingRefundUnavailable
	}
	quote = BillingRefundQuote{SubscriptionID: subscriptionID, ConfigVersion: state.ConfigVersion, AmountUSD: "0.000000000000"}
	if refundFirst > currentNumber {
		start, err := refundPeriodStart(entitlements[purchaseIndex], int(refundFirst))
		if err != nil {
			return quote, nil, state, err
		}
		quote.ExpiresAt = &start
	}
	var items []refundItem
	for _, e := range entitlements[purchaseIndex:] {
		first := max(e.first, int(refundFirst))
		last := int(int64(e.first) + int64(e.count) - 1)
		if first > last {
			continue
		}
		start, err := refundPeriodStart(e, first)
		if err != nil {
			return quote, nil, state, err
		}
		item := refundItem{entitlement: e, first: first, count: last - first + 1, start: start, buyerRefund: "0.000000000000", sellerClawback: "0.000000000000"}
		if first == state.CurrentPeriodNumber {
			if err := addRefundPeriod(&quote, &item, first, 1, currentTenths); err != nil {
				return quote, nil, state, err
			}
			first++
		}
		if first <= last {
			if err := addRefundPeriod(&quote, &item, first, last-first+1, 10); err != nil {
				return quote, nil, state, err
			}
		}
		if seller != "" {
			item.sellerClawback, err = proratedRefundAmount(e.sellerUnit, 10, item.count)
			if err != nil {
				return quote, nil, state, err
			}
			extra := max(0, min(e.first+e.sellerExtraPeriods-1, last)-item.first+1)
			if extra > 0 {
				extraAmount, err := proratedRefundAmount("0.000000000001", 10, extra)
				if err != nil {
					return quote, nil, state, err
				}
				item.sellerClawback, err = billingAdd(item.sellerClawback, extraAmount)
				if err != nil {
					return quote, nil, state, err
				}
			}
		}
		items = append(items, item)
	}
	if !billingPositive(quote.AmountUSD) {
		return quote, nil, state, ErrBillingRefundUnavailable
	}
	body, err := json.Marshal(quote)
	if err != nil {
		return quote, nil, state, err
	}
	quote.QuoteToken = hex.EncodeToString(billingOperationFingerprint(string(body)))
	return quote, items, state, nil
}

func addRefundPeriod(quote *BillingRefundQuote, item *refundItem, first, count, tenths int) error {
	start, err := refundPeriodStart(item.entitlement, first)
	if err != nil {
		return err
	}
	end, err := billingExpiryDays(start, item.entitlement.days, count)
	if err != nil {
		return err
	}
	amount, err := proratedRefundAmount(item.entitlement.paidUnit, tenths, count)
	if err != nil {
		return err
	}
	item.buyerRefund, err = billingAdd(item.buyerRefund, amount)
	if err != nil {
		return err
	}
	quote.AmountUSD, err = billingAdd(quote.AmountUSD, amount)
	if err != nil {
		return err
	}
	quote.PeriodCount += count
	quote.Periods = append(quote.Periods, BillingRefundPeriod{
		EntitlementID: item.entitlement.id, FirstPeriodNumber: first, PeriodCount: count,
		StartsAt: start, EndsAt: end, Ratio: strconv.Itoa(tenths/10) + "." + strconv.Itoa(tenths%10), AmountUSD: amount,
	})
	return nil
}

func (s *Store) RefundBillingSubscription(ctx context.Context, params RefundBillingSubscriptionParams) (BillingRefundResult, error) {
	var result BillingRefundResult
	token, tokenErr := hex.DecodeString(params.QuoteToken)
	if err := validateBillingWrite(params.BillingWriteParams); err != nil || params.UserID != params.ActorUserID ||
		!validUUIDText(params.UserID) || !validUUIDText(params.SubscriptionID) || !validUUIDText(params.OperationID) ||
		tokenErr != nil || len(token) != 32 {
		return result, ErrInvalid
	}
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	fingerprint := billingOperationFingerprint("plan_refund", params.ActorUserID, params.SubscriptionID, params.Reason, params.QuoteToken)
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		seller, err := refundSellerTx(ctx, tx, params.UserID, params.SubscriptionID)
		if err != nil {
			return err
		}
		if err := lockBillingAccountsTx(ctx, tx, params.UserID, seller); err != nil {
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
				return fmt.Errorf("read refund receipt: %w", err)
			}
			result.Ledger = entry
			return nil
		}
		quote, items, state, err := quoteBillingRefundTx(ctx, tx, params.UserID, params.SubscriptionID, seller, params.At)
		if err != nil {
			return err
		}
		if quote.QuoteToken != params.QuoteToken {
			return ErrBillingRefundChanged
		}
		clawback := "0.000000000000"
		for _, item := range items {
			clawback, err = billingAdd(clawback, item.sellerClawback)
			if err != nil {
				return err
			}
			if err := applyRefundItemTx(ctx, tx, params, item); err != nil {
				return err
			}
		}
		if err := cancelRefundedPeriodsTx(ctx, tx, params, state, items[0].first, quote.ExpiresAt); err != nil {
			return err
		}
		stateAfter, err := readBillingSubscriptionStateTx(ctx, tx, params.UserID, params.SubscriptionID, params.At)
		if err != nil {
			return err
		}
		if stateAfter.Plan != nil {
			stateAfter.Plan.HidePurchasedCount()
		}
		for _, entitlement := range stateAfter.Entitlements {
			if entitlement.Plan != nil {
				entitlement.Plan.HidePurchasedCount()
			}
		}
		balance, sequence, lotRemaining, err := creditBillingCashTx(ctx, tx, params.UserID, quote.AmountUSD, params.At)
		if err != nil {
			return err
		}
		result = BillingRefundResult{BillingRefundQuote: quote, Subscription: stateAfter, BalanceUSD: balance}
		snapshot, err := json.Marshal(struct {
			BillingRefundQuote
			Subscription BillingSubscriptionState `json:"subscription"`
			BalanceUSD   string                   `json:"balance_usd"`
		}{quote, stateAfter, balance})
		if err != nil {
			return err
		}
		entry, err := scanBillingLedgerEntry(tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries
			(user_id,operation_id,entry_type,amount_usd,cash_delta_usd,balance_after_usd,subscription_tier,subscription_period_id,reason,actor_user_id,created_at,transaction_snapshot)
			VALUES ($1,$2,'plan_refund',$3::numeric,$3::numeric,$4::numeric,$5,$6,$7,$8,$9,$10) RETURNING `+billingLedgerColumns,
			params.UserID, params.OperationID, quote.AmountUSD, balance, state.Tier, state.PeriodID, params.Reason, params.ActorUserID, params.At, snapshot))
		if err != nil {
			return mapDBError("record plan refund ledger", err)
		}
		if err := insertBillingCashLotTx(ctx, tx, params.UserID, sequence, entry.ID, quote.AmountUSD, lotRemaining, params.At); err != nil {
			return err
		}
		if seller != "" && billingPositive(clawback) {
			sellerBalance, err := debitBillingCashTx(ctx, tx, seller, clawback, params.At)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO billing_ledger_entries
				(user_id,entry_type,amount_usd,cash_delta_usd,balance_after_usd,reason,created_at)
				VALUES ($1,'plan_sale_refund',$2::numeric,-$2::numeric,$3::numeric,$4,$5)`,
				seller, clawback, sellerBalance, "套餐销售退款："+state.Name, params.At)
			if err != nil {
				return mapDBError("record seller refund ledger", err)
			}
		}
		result.Ledger = entry
		if err := finishBillingOperationTx(ctx, tx, params.OperationID, entry.ID); err != nil {
			return err
		}
		return appendBillingAuditTx(ctx, tx, params.BillingWriteParams, "billing.plan_refund", "subscription", state.ID, map[string]any{
			"operation_id": params.OperationID, "period_count": quote.PeriodCount, "amount_usd": quote.AmountUSD, "seller_clawback_usd": clawback,
		})
	})
	return result, err
}

func applyRefundItemTx(ctx context.Context, tx *sql.Tx, params RefundBillingSubscriptionParams, item refundItem) error {
	e := item.entitlement
	if item.first == e.first {
		if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements SET superseded_at=$2 WHERE id=$1`, e.id, params.At); err != nil {
			return mapDBError("cancel refunded entitlement", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_entitlements SET period_count=$2,ends_at=$3 WHERE id=$1`,
			e.id, item.first-e.first, item.start); err != nil {
			return mapDBError("shorten partially refunded entitlement", err)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO billing_subscription_refunds
		(operation_id,entitlement_id,subscription_id,buyer_user_id,purchase_operation_id,purchase_sale_id,seller_user_id,
		first_period_number,period_count,buyer_refund_usd,seller_clawback_usd,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::numeric,$11::numeric,$12)`,
		params.OperationID, e.id, params.SubscriptionID, params.UserID, e.operationID, e.saleID, valueOrNil(e.sellerID),
		item.first, item.count, item.buyerRefund, item.sellerClawback, params.At)
	return mapDBError("record refunded periods", err)
}

func cancelRefundedPeriodsTx(ctx context.Context, tx *sql.Tx, params RefundBillingSubscriptionParams, state BillingSubscriptionState, firstRefunded int, expiresAt *time.Time) error {
	if expiresAt != nil {
		_, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET period_count=$4,expires_at=$2,
			updated_at=$3,config_version=nextval('billing_subscription_config_versions') WHERE id=$1`,
			state.ID, *expiresAt, params.At, firstRefunded-1)
		return mapDBError("shorten refunded subscription", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE billing_subscription_periods SET closed_at=$2,close_reason='refund'
		WHERE id=$1 AND closed_at IS NULL`, state.PeriodID, params.At); err != nil {
		return mapDBError("close refunded subscription period", err)
	}
	_, err := tx.ExecContext(ctx, `UPDATE billing_subscriptions SET enabled=false,disabled_at=$2,expires_at=$2,
		period_count=current_period_number,updated_at=$2,plan_id=NULL,plan_version=NULL,config_version=nextval('billing_subscription_config_versions') WHERE id=$1`,
		state.ID, params.At)
	return mapDBError("disable refunded subscription", err)
}
