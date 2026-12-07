package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type UsageChargeSummary struct {
	FirstAt         time.Time `json:"first_at"`
	LastAt          time.Time `json:"last_at"`
	Requests        int64     `json:"requests"`
	ChargedUSD      string    `json:"charged_usd"`
	SubscriptionUSD string    `json:"subscription_usd"`
	CashUSD         string    `json:"cash_usd"`
	GroupUSD        string    `json:"group_usd"`
	UncoveredUSD    string    `json:"uncovered_usd"`
}

type BillingLedgerRow struct {
	*BillingLedgerEntry
	Summary *UsageChargeSummary `json:"summary,omitempty"`
}

// Each non-request operation starts a new section. Within it the operation
// sorts first, followed by the run of older charges (if present). Section
// zero contains any charges newer than the first operation.
const billingLedgerSectionsSQL = `WITH marked AS (
	SELECT id, created_at, entry_type = 'usage_charge' AS is_charge,
		count(*) FILTER (WHERE entry_type <> 'usage_charge') OVER (
			ORDER BY created_at DESC, id DESC ROWS UNBOUNDED PRECEDING) AS section,
		charged_usd, personal_charged_usd, cash_delta_usd, group_charged_usd, uncovered_usd
	FROM billing_ledger_entries WHERE user_id = $1
)`

// A request cash delta is negative. Removing that debit from the personal
// charge leaves the subscription share, including for overdrafts.
const foldedBillingLedgerSQL = billingLedgerSectionsSQL + `, page AS (
	SELECT count(*) OVER () AS total, section, is_charge, max(id) AS sample_id, min(created_at) AS first_at,
		max(created_at) AS last_at, count(*) AS requests,
		coalesce(sum(charged_usd), 0) AS charged,
		coalesce(sum(personal_charged_usd + cash_delta_usd), 0) AS subscription,
		-sum(cash_delta_usd) AS cash, coalesce(sum(group_charged_usd), 0) AS group_paid,
		coalesce(sum(uncovered_usd), 0) AS uncovered
	FROM marked GROUP BY section, is_charge
	ORDER BY section, is_charge LIMIT $2 OFFSET $3
)
SELECT ` + billingLedgerColumns + `, total, is_charge, first_at, last_at, requests,
	charged::text, subscription::text, cash::text, group_paid::text, uncovered::text
FROM page JOIN billing_ledger_entries ON id = sample_id ORDER BY section, is_charge`

func foldedBillingLedgerTx(ctx context.Context, tx *sql.Tx, userID string, limit, offset int) ([]BillingLedgerRow, int64, error) {
	rows, err := tx.QueryContext(ctx, foldedBillingLedgerSQL, userID, limit, offset)
	if err != nil {
		return nil, 0, mapDBError("list folded billing ledger", err)
	}
	defer rows.Close()
	page := []BillingLedgerRow{}
	var total int64
	for rows.Next() {
		var summary UsageChargeSummary
		var isCharge bool
		entry, err := scanBillingLedgerEntry(rows, &total, &isCharge, &summary.FirstAt, &summary.LastAt, &summary.Requests,
			&summary.ChargedUSD, &summary.SubscriptionUSD, &summary.CashUSD, &summary.GroupUSD, &summary.UncoveredUSD)
		if err != nil {
			return nil, 0, fmt.Errorf("scan folded billing ledger: %w", err)
		}
		if isCharge {
			page = append(page, BillingLedgerRow{Summary: &summary})
		} else {
			page = append(page, BillingLedgerRow{BillingLedgerEntry: &entry})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, mapDBError("iterate folded billing ledger", err)
	}
	// A page beyond the end has no row carrying the window count.
	if offset > 0 && len(page) == 0 {
		err = tx.QueryRowContext(ctx, billingLedgerSectionsSQL+`
			SELECT count(*) FROM (SELECT 1 FROM marked GROUP BY section, is_charge) AS groups`, userID).Scan(&total)
		if err != nil {
			return nil, 0, mapDBError("count folded billing ledger", err)
		}
	}
	return page, total, nil
}
