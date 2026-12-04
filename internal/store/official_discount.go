package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

// ErrOfficialDiscountChanged means the buyer confirmed a price under a
// different official discount than the one now in effect.
var ErrOfficialDiscountChanged = fmt.Errorf("official discount changed: %w", ErrBillingPlanChanged)

// OfficialDiscount is the Owner's site-wide discount on official plans. Ratio
// is a canonical decimal string such as "0.85" or "1".
type OfficialDiscount struct {
	Enabled   bool      `json:"enabled"`
	Ratio     string    `json:"ratio"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Active reports whether purchases and renewals of official plans are
// currently discounted.
func (d OfficialDiscount) Active() bool {
	if !d.Enabled {
		return false
	}
	ratio, err := decimal.ParseDiscountRatio(d.Ratio)
	return err == nil && ratio != "1"
}

// EffectiveRatio is the ratio a purchase is charged at right now: the
// configured ratio while the discount is active, otherwise "1".
func (d OfficialDiscount) EffectiveRatio() string {
	if d.Active() {
		ratio, _ := decimal.ParseDiscountRatio(d.Ratio)
		return ratio
	}
	return "1"
}

// PlanDiscountApplied records the official discount a purchase or renewal
// was charged under. TotalUSD on the transaction is the discounted total.
type PlanDiscountApplied struct {
	Ratio        string `json:"ratio"`
	Revision     int64  `json:"revision"`
	UnitPriceUSD string `json:"unit_price_usd"`
	ListTotalUSD string `json:"list_total_usd"`
}

// BillingPromotions is what every signed-in user sees about current price
// promotions. A nil field is absent or unreadable.
type BillingPromotions struct {
	OfficialDiscount *OfficialDiscount `json:"official_discount,omitempty"`
	DefaultChannel   *BillingChannel   `json:"default_channel,omitempty"`
}

type OfficialDiscountWriteParams struct {
	BillingWriteParams
	Enabled  bool
	Ratio    string
	Revision int64
}

// The discount table must live in the same schema as the billing tables, so a
// fixture whose search path also reaches another schema never reads a
// foreign setting.
const officialDiscountSchemaSQL = `COALESCE((SELECT a.relnamespace=b.relnamespace FROM pg_class a, pg_class b
	WHERE a.oid=to_regclass('official_discount_settings') AND b.oid=to_regclass('billing_plans')), false)`

// trim_scale keeps the ratio in the six-decimal input form ParseDiscountRatio
// accepts; NUMERIC(30,12)::text would carry twelve.
const officialDiscountColumns = `enabled,trim_scale(ratio)::text,revision,updated_at`

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func scanOfficialDiscount(row rowScanner) (OfficialDiscount, error) {
	var value OfficialDiscount
	if err := row.Scan(&value.Enabled, &value.Ratio, &value.Revision, &value.UpdatedAt); err != nil {
		return value, err
	}
	ratio, err := decimal.ParseDiscountRatio(value.Ratio)
	if err != nil {
		return value, errors.New("stored official discount ratio is invalid")
	}
	value.Ratio, value.UpdatedAt = ratio, value.UpdatedAt.UTC()
	return value, nil
}

// readOfficialDiscountTx reads the singleton setting. present is false on a
// schema from before migration 0060. A purchase reads it with lock so the
// Owner cannot change the discount between the check and the charge.
func readOfficialDiscountTx(ctx context.Context, q rowQueryer, lock bool) (OfficialDiscount, bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx, `SELECT `+officialDiscountSchemaSQL).Scan(&present); err != nil {
		return OfficialDiscount{}, false, mapDBError("check official discount schema", err)
	}
	if !present {
		return OfficialDiscount{}, false, nil
	}
	query := `SELECT ` + officialDiscountColumns + ` FROM official_discount_settings WHERE singleton`
	if lock {
		query += ` FOR SHARE`
	}
	value, err := scanOfficialDiscount(q.QueryRowContext(ctx, query))
	if err != nil {
		return OfficialDiscount{}, false, mapDBError("read official discount", err)
	}
	return value, true, nil
}

// OfficialDiscount reads the current setting. It returns ErrNotFound on a
// schema without the setting.
func (s *Store) OfficialDiscount(ctx context.Context) (OfficialDiscount, error) {
	var value OfficialDiscount
	err := s.withTx(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) error {
		discount, present, err := readOfficialDiscountTx(ctx, tx, false)
		if err != nil {
			return err
		}
		if !present {
			return fmt.Errorf("official discount is unavailable: %w", ErrNotFound)
		}
		value = discount
		return nil
	})
	return value, err
}

// BillingPromotions reads the official discount and the default channel in
// one snapshot. A read-only transaction cannot take FOR SHARE locks, and none
// are needed for display.
func (s *Store) BillingPromotions(ctx context.Context) (BillingPromotions, error) {
	var value BillingPromotions
	err := s.withTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *sql.Tx) error {
		discount, present, err := readOfficialDiscountTx(ctx, tx, false)
		if err != nil {
			return err
		}
		if present {
			value.OfficialDiscount = &discount
		}
		channels, err := billingChannelSchema(ctx, tx)
		if err != nil || !channels {
			return err
		}
		channel, err := scanBillingChannel(tx.QueryRowContext(ctx, `SELECT `+billingChannelJSON+` FROM billing_channels c WHERE c.is_default`))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return mapDBError("read default billing channel", err)
		}
		value.DefaultChannel = &channel
		return nil
	})
	if err != nil {
		return BillingPromotions{}, err
	}
	return value, nil
}

// SetOfficialDiscount changes the site-wide discount. It follows the channel
// write protocol: an idempotent operation ID, an optimistic revision, one
// global ledger entry and one audit event.
func (s *Store) SetOfficialDiscount(ctx context.Context, params OfficialDiscountWriteParams) (OfficialDiscount, error) {
	var result OfficialDiscount
	if err := validateBillingWrite(params.BillingWriteParams); err != nil {
		return result, err
	}
	ratio, err := decimal.ParseDiscountRatio(params.Ratio)
	if err != nil || params.Revision < 1 {
		return result, fmt.Errorf("%w: invalid official discount", ErrInvalid)
	}
	params.Ratio = ratio
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	fingerprint := billingOperationFingerprint("official_discount", params.ActorUserID, params.Reason,
		strconv.FormatBool(params.Enabled), params.Ratio, strconv.FormatInt(params.Revision, 10))
	err = s.withTx(ctx, nil, func(tx *sql.Tx) error {
		created, replayID, err := claimBillingOperationTx(ctx, tx, params.BillingWriteParams, "official_discount", "", fingerprint)
		if err != nil {
			return err
		}
		if !created {
			entry, err := replayBillingLedgerTx(ctx, tx, *replayID)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(entry.TransactionSnapshot, &result); err != nil {
				return fmt.Errorf("read official discount snapshot: %w", err)
			}
			return nil
		}
		previous, err := scanOfficialDiscount(tx.QueryRowContext(ctx, `SELECT `+officialDiscountColumns+` FROM official_discount_settings WHERE singleton FOR UPDATE`))
		if err != nil {
			return mapDBError("lock official discount", err)
		}
		if previous.Revision != params.Revision {
			return fmt.Errorf("official discount revision changed: %w", ErrConflict)
		}
		result, err = scanOfficialDiscount(tx.QueryRowContext(ctx, `UPDATE official_discount_settings
			SET enabled=$1,ratio=$2::numeric,revision=revision+1,updated_at=$3
			WHERE singleton RETURNING `+officialDiscountColumns, params.Enabled, params.Ratio, params.At))
		if err != nil {
			return mapDBError("save official discount", err)
		}
		snapshot, err := json.Marshal(result)
		if err != nil {
			return err
		}
		var ledgerID int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries
			(operation_id,entry_type,reason,actor_user_id,created_at,transaction_snapshot)
			VALUES($1,'official_discount',$2,$3,$4,$5::jsonb) RETURNING id`,
			params.OperationID, params.Reason, params.ActorUserID, params.At, snapshot).Scan(&ledgerID); err != nil {
			return mapDBError("record official discount change", err)
		}
		if err := finishBillingOperationTx(ctx, tx, params.OperationID, ledgerID); err != nil {
			return err
		}
		return appendBillingAuditTx(ctx, tx, params.BillingWriteParams, "billing.official_discount_updated", "billing_settings", "official_discount",
			map[string]any{"operation_id": params.OperationID, "reason": params.Reason,
				"previous": map[string]any{"enabled": previous.Enabled, "ratio": previous.Ratio, "revision": previous.Revision},
				"current":  map[string]any{"enabled": result.Enabled, "ratio": result.Ratio, "revision": result.Revision}})
	})
	return result, err
}

// officialPlanDiscountTx checks the buyer's confirmed ratio against the
// current one for an official plan and returns the discount to charge, or nil
// when none applies. The caller holds the plan lock; the shared lock on the
// setting keeps it fixed until the charge commits.
func officialPlanDiscountTx(ctx context.Context, tx *sql.Tx, provided string) (*OfficialDiscount, error) {
	confirmed := "1"
	if provided != "" {
		var err error
		if confirmed, err = decimal.ParseDiscountRatio(provided); err != nil {
			return nil, fmt.Errorf("%w: invalid discount ratio", ErrInvalid)
		}
	}
	discount, present, err := readOfficialDiscountTx(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	effective := "1"
	if present {
		effective = discount.EffectiveRatio()
	}
	if confirmed != effective {
		return nil, ErrOfficialDiscountChanged
	}
	if !present || !discount.Active() {
		return nil, nil
	}
	return &discount, nil
}
