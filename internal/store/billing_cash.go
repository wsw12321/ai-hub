package store

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"time"
)

type billingCashCredit struct {
	BalanceUSD string
	userID     string
	amountUSD  string
	remaining  string
	sequence   int64
	at         time.Time
}

// The caller holds the account lock. Only the part of a credit left after
// paying any debt is available for future purchases or usage.
func creditBillingCashTx(ctx context.Context, tx *sql.Tx, userID, amount string, at time.Time) (billingCashCredit, error) {
	credit := billingCashCredit{userID: userID, amountUSD: amount, at: at}
	err := tx.QueryRowContext(ctx, `UPDATE billing_accounts
		SET balance_usd=balance_usd+$2::numeric, next_cash_lot_sequence=next_cash_lot_sequence+1, updated_at=$3
		WHERE user_id=$1
		RETURNING balance_usd::text, next_cash_lot_sequence-1,
			GREATEST(LEAST(balance_usd,$2::numeric),0)::text`, userID, amount, at).
		Scan(&credit.BalanceUSD, &credit.sequence, &credit.remaining)
	return credit, mapDBError("credit billing account", err)
}

func (c billingCashCredit) recordLot(ctx context.Context, tx *sql.Tx, ledgerEntryID int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO billing_cash_credit_lots
		(user_id,lot_sequence,source_ledger_entry_id,original_usd,remaining_usd,created_at)
		VALUES ($1,$2,$3,$4::numeric,$5::numeric,$6)`, c.userID, c.sequence, ledgerEntryID, c.amountUSD, c.remaining, c.at)
	return mapDBError("create billing cash credit lot", err)
}

type billingCashLotDebit struct {
	id     int64
	amount string
}

// The caller holds the account lock. Consume lots in FIFO order up to the
// specified sequence cutoff, leaving any unpaid amount in remaining.
func debitBillingCashLotsTx(ctx context.Context, tx *sql.Tx, userID string, cutoff *int64, remaining *big.Rat) ([]billingCashLotDebit, error) {
	if remaining.Sign() == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,remaining_usd::text FROM billing_cash_credit_lots
		WHERE user_id=$1 AND remaining_usd>0 AND ($2::bigint IS NULL OR lot_sequence<=$2)
		ORDER BY lot_sequence FOR UPDATE`, userID, cutoff)
	if err != nil {
		return nil, mapDBError("lock billing cash credit lots", err)
	}
	defer rows.Close()
	var debits []billingCashLotDebit
	for remaining.Sign() > 0 && rows.Next() {
		var debit billingCashLotDebit
		var available string
		if err := rows.Scan(&debit.id, &available); err != nil {
			return nil, fmt.Errorf("scan billing cash credit lot: %w", err)
		}
		debit.amount, err = debitBillingSource(remaining, available, fundingChannel{})
		if err != nil {
			return nil, err
		}
		if billingPositive(debit.amount) {
			debits = append(debits, debit)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close billing cash credit lots: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate billing cash credit lots: %w", err)
	}
	for _, debit := range debits {
		if _, err := tx.ExecContext(ctx, `UPDATE billing_cash_credit_lots
			SET remaining_usd=remaining_usd-$2::numeric WHERE id=$1`, debit.id, debit.amount); err != nil {
			return nil, mapDBError("debit billing cash credit lot", err)
		}
	}
	return debits, nil
}

// Only a positive cash balance is backed by spendable lots. Any uncovered part
// of the debit posts to the account as debt. The caller holds the account lock.
func debitBillingCashTx(ctx context.Context, tx *sql.Tx, userID, amount string, at time.Time) (string, error) {
	var balance string
	if err := tx.QueryRowContext(ctx, `SELECT balance_usd::text FROM billing_accounts WHERE user_id=$1`, userID).Scan(&balance); err != nil {
		return "", mapDBError("read billing account balance", err)
	}
	if err := debitBillingCashBalanceLotsTx(ctx, tx, userID, balance, amount); err != nil {
		return "", err
	}
	return recordBillingCashDebitTx(ctx, tx, userID, amount, at)
}

func debitBillingCashBalanceLotsTx(ctx context.Context, tx *sql.Tx, userID, balance, amount string) error {
	if !billingPositive(balance) {
		return nil
	}
	available, err := billingMin(balance, amount)
	if err != nil {
		return err
	}
	remaining, err := billingRat(available)
	if err != nil {
		return err
	}
	if _, err := debitBillingCashLotsTx(ctx, tx, userID, nil, remaining); err != nil {
		return err
	}
	if remaining.Sign() > 0 {
		return fmt.Errorf("cash lots do not reconcile with account: %w", ErrConflict)
	}
	return nil
}

func recordBillingCashDebitTx(ctx context.Context, tx *sql.Tx, userID, amount string, at time.Time) (string, error) {
	var balance string
	err := tx.QueryRowContext(ctx, `UPDATE billing_accounts SET balance_usd=balance_usd-$2::numeric, updated_at=$3
		WHERE user_id=$1 RETURNING balance_usd::text`, userID, amount, at).Scan(&balance)
	return balance, mapDBError("debit billing account", err)
}
