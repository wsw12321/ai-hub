package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// creditBillingCashTx allocates a cash lot sequence and returns the part of the
// credit still available after paying the account's debt. The caller holds the
// account lock and records the ledger entry before inserting the lot.
func creditBillingCashTx(ctx context.Context, tx *sql.Tx, userID, amount string, at time.Time) (balance string, sequence int64, lotRemaining string, err error) {
	if err = tx.QueryRowContext(ctx, `
		UPDATE billing_accounts SET balance_usd = balance_usd + $2::numeric,
			next_cash_lot_sequence = next_cash_lot_sequence + 1, updated_at = $3
		WHERE user_id = $1
		RETURNING balance_usd::text, next_cash_lot_sequence - 1,
			GREATEST(LEAST($2::numeric, balance_usd), 0)::text`,
		userID, amount, at).Scan(&balance, &sequence, &lotRemaining); err != nil {
		err = mapDBError("credit billing cash", err)
	}
	return
}

func insertBillingCashLotTx(ctx context.Context, tx *sql.Tx, userID string, sequence, ledgerID int64, amount, remaining string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_cash_credit_lots
			(user_id, lot_sequence, source_ledger_entry_id, original_usd, remaining_usd, created_at)
		VALUES ($1,$2,$3,$4::numeric,$5::numeric,$6)`,
		userID, sequence, ledgerID, amount, remaining, at); err != nil {
		return mapDBError("record billing cash lot", err)
	}
	return nil
}

// drainBillingCashLotsTx consumes available cash in FIFO order, returning the
// amount not covered by the lots. The caller holds the account lock.
func drainBillingCashLotsTx(ctx context.Context, tx *sql.Tx, userID, amount string) (string, error) {
	if !billingPositive(amount) {
		return amount, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, remaining_usd::text
		FROM billing_cash_credit_lots WHERE user_id=$1 AND remaining_usd>0
		ORDER BY lot_sequence FOR UPDATE`, userID)
	if err != nil {
		return "", mapDBError("lock cash credit lots", err)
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
			return "", mapDBError("scan cash credit lot", err)
		}
		lots = append(lots, lot)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, lot := range lots {
		if !billingPositive(amount) {
			break
		}
		deduction, err := billingMin(amount, lot.remaining)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE billing_cash_credit_lots
			SET remaining_usd=remaining_usd-$2::numeric WHERE id=$1`, lot.id, deduction); err != nil {
			return "", mapDBError("debit cash credit lot", err)
		}
		amount, err = billingSubtract(amount, deduction)
		if err != nil {
			return "", err
		}
	}
	return amount, nil
}

// debitBillingCashTx withdraws the full amount, consuming available lots first
// and allowing debt for any remainder. Purchases separately require sufficient
// funds before calling the debit logic.
func debitBillingCashTx(ctx context.Context, tx *sql.Tx, userID, amount string, at time.Time) (string, error) {
	return debitBillingCashWithAllocationsTx(ctx, tx, userID, amount, "0", at)
}

// debitBillingCashWithAllocationsTx accounts for cash lots already consumed by
// admission-bound settlement allocations. A remaining debit can offset other
// credits as debt repayment, while those lots do not fund the old reservation.
func debitBillingCashWithAllocationsTx(ctx context.Context, tx *sql.Tx, userID, amount, allocated string, at time.Time) (string, error) {
	remaining, err := billingSubtract(amount, allocated)
	if err != nil {
		return "", err
	}
	shortfall, err := drainBillingCashLotsTx(ctx, tx, userID, remaining)
	if err != nil {
		return "", err
	}
	var balance, expectedShortfall string
	if err := tx.QueryRowContext(ctx, `UPDATE billing_accounts
		SET balance_usd=balance_usd-$2::numeric,updated_at=$3 WHERE user_id=$1
		RETURNING balance_usd::text,
			(LEAST($2::numeric,GREATEST(-balance_usd,0)))::text`,
		userID, amount, at).Scan(&balance, &expectedShortfall); err != nil {
		return "", mapDBError("debit billing account", err)
	}
	if difference, err := billingSubtract(shortfall, expectedShortfall); err != nil {
		return "", err
	} else if difference != "0.000000000000" {
		return "", fmt.Errorf("cash lots do not reconcile with account: %w", ErrConflict)
	}
	return balance, nil
}
