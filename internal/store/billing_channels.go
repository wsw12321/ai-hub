package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	decimal "github.com/wsw/codex-gateway/internal/billing"
	"github.com/wsw/codex-gateway/internal/config"
)

type BillingChannel struct {
	ID        string                          `json:"id"`
	Name      string                          `json:"name"`
	IsDefault bool                            `json:"is_default"`
	Families  map[string]BillingChannelFamily `json:"families"`
	Revision  int64                           `json:"revision"`
}

type BillingChannelFamily struct {
	Enabled    bool   `json:"enabled"`
	Multiplier string `json:"multiplier"`
}

type BillingChannelWriteParams struct {
	BillingWriteParams
	ChannelID string
	Name      string
	Families  map[string]BillingChannelFamily
	Revision  int64
}

type DeleteBillingChannelParams struct {
	BillingWriteParams
	ChannelID string
	Revision  int64
}

var (
	ErrDefaultBillingChannel = fmt.Errorf("default billing channel must stay available: %w", ErrConflict)
	ErrBillingChannelInUse   = fmt.Errorf("billing channel is assigned to a plan: %w", ErrConflict)
)

var billingChannelFamilies = [...]string{config.ModelFamilyGPT, config.ModelFamilyGemini, config.ModelFamilyClaude}

// The numeric values are strings so both API clients and historical snapshots
// retain their exact precision.
const billingChannelJSON = `jsonb_build_object(
	'id',c.id,'name',c.name,'is_default',c.is_default,'revision',c.revision,
	'families',jsonb_build_object(
		'gpt',jsonb_build_object('enabled',c.gpt_enabled,'multiplier',c.gpt_multiplier::text),
		'gemini',jsonb_build_object('enabled',c.gemini_enabled,'multiplier',c.gemini_multiplier::text),
		'claude',jsonb_build_object('enabled',c.claude_enabled,'multiplier',c.claude_multiplier::text)))`

// Older integration fixtures can shadow the billing tables with copies from
// before the migration while leaving the channel table on the search path.
const billingChannelSchemaSQL = `EXISTS (SELECT 1 FROM pg_attribute
	WHERE attrelid=to_regclass('billing_plans') AND attname='channel_id' AND NOT attisdropped)
	AND EXISTS (SELECT 1 FROM pg_attribute
	WHERE attrelid=to_regclass('billing_reservations') AND attname='channel_snapshot' AND NOT attisdropped)`

func billingChannelSchema(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	var present bool
	err := db.QueryRowContext(ctx, `SELECT `+billingChannelSchemaSQL).Scan(&present)
	return present, mapDBError("check billing channels schema", err)
}

func scanBillingChannel(row rowScanner) (BillingChannel, error) {
	var channel BillingChannel
	var raw []byte
	err := row.Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &channel)
	}
	return channel, err
}

func (s *Store) ListBillingChannels(ctx context.Context) ([]BillingChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+billingChannelJSON+` FROM billing_channels c ORDER BY c.is_default DESC,c.name,c.id`)
	if err != nil {
		return nil, mapDBError("list billing channels", err)
	}
	defer rows.Close()
	channels := make([]BillingChannel, 0)
	for rows.Next() {
		channel, err := scanBillingChannel(rows)
		if err != nil {
			return nil, mapDBError("scan billing channel", err)
		}
		channels = append(channels, channel)
	}
	return channels, mapDBError("iterate billing channels", rows.Err())
}

func normalizeBillingChannel(params *BillingChannelWriteParams) error {
	params.Name = strings.TrimSpace(params.Name)
	if !utf8.ValidString(params.Name) || utf8.RuneCountInString(params.Name) < 1 ||
		utf8.RuneCountInString(params.Name) > 100 || strings.ContainsRune(params.Name, 0) ||
		len(params.Families) != len(billingChannelFamilies) {
		return fmt.Errorf("%w: invalid billing channel", ErrInvalid)
	}
	normalized := make(map[string]BillingChannelFamily, len(billingChannelFamilies))
	for _, family := range billingChannelFamilies {
		value := params.Families[family]
		multiplier, err := decimal.ParseMultiplier(value.Multiplier)
		if err != nil {
			return fmt.Errorf("%w: invalid %s channel multiplier", ErrInvalid, family)
		}
		normalized[family] = BillingChannelFamily{Enabled: value.Enabled, Multiplier: multiplier}
	}
	params.Families = normalized
	return nil
}

func (s *Store) CreateBillingChannel(ctx context.Context, params BillingChannelWriteParams) (BillingChannel, error) {
	if params.ChannelID != "" || params.Revision != 0 {
		return BillingChannel{}, fmt.Errorf("%w: create billing channel does not accept an ID or revision", ErrInvalid)
	}
	return s.writeBillingChannel(ctx, params, "create")
}

func (s *Store) UpdateBillingChannel(ctx context.Context, params BillingChannelWriteParams) (BillingChannel, error) {
	return s.writeBillingChannel(ctx, params, "update")
}

func (s *Store) DeleteBillingChannel(ctx context.Context, params DeleteBillingChannelParams) error {
	_, err := s.writeBillingChannel(ctx, BillingChannelWriteParams{
		BillingWriteParams: params.BillingWriteParams, ChannelID: params.ChannelID, Revision: params.Revision,
	}, "delete")
	return err
}

func (s *Store) writeBillingChannel(ctx context.Context, params BillingChannelWriteParams, action string) (BillingChannel, error) {
	var channel BillingChannel
	if err := validateBillingWrite(params.BillingWriteParams); err != nil {
		return channel, err
	}
	if action != "create" && (!validUUIDText(params.ChannelID) || params.Revision < 1) {
		return channel, fmt.Errorf("%w: billing channel ID and revision are required", ErrInvalid)
	}
	if action != "delete" {
		if err := normalizeBillingChannel(&params); err != nil {
			return channel, err
		}
	}
	params.At = normalizedBillingTime(params.At, s.now)
	params.Reason = strings.TrimSpace(params.Reason)
	fingerprintParts := []string{"channel_write", action, params.ActorUserID, params.Reason, params.ChannelID, strconv.FormatInt(params.Revision, 10), params.Name}
	for _, family := range billingChannelFamilies {
		value := params.Families[family]
		fingerprintParts = append(fingerprintParts, family, strconv.FormatBool(value.Enabled), value.Multiplier)
	}
	fingerprint := billingOperationFingerprint(fingerprintParts...)
	err := s.withTx(ctx, nil, func(tx *sql.Tx) error {
		created, replayID, err := claimBillingOperationTx(ctx, tx, params.BillingWriteParams, "channel_write", "", fingerprint)
		if err != nil {
			return err
		}
		if !created {
			entry, err := replayBillingLedgerTx(ctx, tx, *replayID)
			if err != nil {
				return err
			}
			return json.Unmarshal(entry.TransactionSnapshot, &channel)
		}

		var previous BillingChannel
		if action != "create" {
			previous, err = scanBillingChannel(tx.QueryRowContext(ctx, `SELECT `+billingChannelJSON+` FROM billing_channels c WHERE c.id=$1 FOR UPDATE`, params.ChannelID))
			if err != nil {
				return mapDBError("lock billing channel", err)
			}
			if previous.Revision != params.Revision {
				return fmt.Errorf("billing channel changed: %w", ErrConflict)
			}
			if previous.IsDefault && (action == "delete" || params.Name != previous.Name || !params.Families["gpt"].Enabled ||
				!params.Families["gemini"].Enabled || !params.Families["claude"].Enabled) {
				return ErrDefaultBillingChannel
			}
		}
		gpt, gemini, claude := params.Families["gpt"], params.Families["gemini"], params.Families["claude"]
		switch action {
		case "create":
			channel, err = scanBillingChannel(tx.QueryRowContext(ctx, `INSERT INTO billing_channels AS c
				(name,gpt_enabled,gpt_multiplier,gemini_enabled,gemini_multiplier,claude_enabled,claude_multiplier)
				VALUES ($1,$2,$3::numeric,$4,$5::numeric,$6,$7::numeric) RETURNING `+billingChannelJSON,
				params.Name, gpt.Enabled, gpt.Multiplier, gemini.Enabled, gemini.Multiplier, claude.Enabled, claude.Multiplier))
		case "update":
			channel, err = scanBillingChannel(tx.QueryRowContext(ctx, `UPDATE billing_channels c SET
				name=$1,gpt_enabled=$2,gpt_multiplier=$3::numeric,gemini_enabled=$4,gemini_multiplier=$5::numeric,
				claude_enabled=$6,claude_multiplier=$7::numeric,revision=revision+1
				WHERE id=$8 RETURNING `+billingChannelJSON,
				params.Name, gpt.Enabled, gpt.Multiplier, gemini.Enabled, gemini.Multiplier, claude.Enabled, claude.Multiplier, params.ChannelID))
		case "delete":
			var referenced bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM billing_plans WHERE channel_id=$1)`, params.ChannelID).Scan(&referenced); err != nil {
				return mapDBError("check billing channel references", err)
			}
			if referenced {
				return ErrBillingChannelInUse
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM billing_channels WHERE id=$1`, params.ChannelID)
			channel = previous
		}
		if err != nil {
			return mapDBError("save billing channel", err)
		}
		snapshot, err := json.Marshal(channel)
		if err != nil {
			return err
		}
		var ledgerID int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO billing_ledger_entries
			(operation_id,entry_type,reason,actor_user_id,created_at,transaction_snapshot)
			VALUES($1,'channel_write',$2,$3,$4,$5::jsonb) RETURNING id`,
			params.OperationID, params.Reason, params.ActorUserID, params.At, snapshot).Scan(&ledgerID); err != nil {
			return mapDBError("record billing channel change", err)
		}
		if err := finishBillingOperationTx(ctx, tx, params.OperationID, ledgerID); err != nil {
			return err
		}
		return appendBillingAuditTx(ctx, tx, params.BillingWriteParams, "billing.channel_"+action, "billing_channel", channel.ID,
			map[string]any{"operation_id": params.OperationID, "reason": params.Reason, "name": channel.Name, "revision": channel.Revision,
				"gpt":    map[string]any{"enabled": channel.Families["gpt"].Enabled, "multiplier": channel.Families["gpt"].Multiplier},
				"gemini": map[string]any{"enabled": channel.Families["gemini"].Enabled, "multiplier": channel.Families["gemini"].Multiplier},
				"claude": map[string]any{"enabled": channel.Families["claude"].Enabled, "multiplier": channel.Families["claude"].Multiplier}})
	})
	return channel, err
}

func resolveBillingPlanChannelTx(ctx context.Context, tx *sql.Tx, id string) (BillingChannel, error) {
	query := `SELECT ` + billingChannelJSON + ` FROM billing_channels c WHERE c.id=$1 FOR SHARE`
	var row *sql.Row
	if id == "" {
		row = tx.QueryRowContext(ctx, `SELECT `+billingChannelJSON+` FROM billing_channels c WHERE c.is_default FOR SHARE`)
	} else {
		row = tx.QueryRowContext(ctx, query, id)
	}
	channel, err := scanBillingChannel(row)
	if errors.Is(err, sql.ErrNoRows) && id != "" {
		return BillingChannel{}, fmt.Errorf("billing channel does not exist: %w", ErrInvalid)
	}
	return channel, mapDBError("read billing plan channel", err)
}
