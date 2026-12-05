package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// maxSellerSubscriptions bounds one seller's sold-subscription list.
const maxSellerSubscriptions = 500

// SellerSubscriptionUsage is the usage one sold subscription paid for,
// grouped by model or by upstream account.
type SellerSubscriptionUsage struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Provider     string `json:"provider,omitempty"`
	Requests     int64  `json:"requests"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	ChargedUSD   string `json:"charged_usd"`
}

// SellerSubscription is one subscription bought from a seller's plan, as the
// seller sees it: the buyer's view of the subscription plus what it consumed.
// BuyerName is empty unless the Owner lets sellers see buyer names; the
// buyer's user ID is never included.
type SellerSubscription struct {
	ID                  string                    `json:"id"`
	PlanID              string                    `json:"plan_id"`
	PlanName            string                    `json:"plan_name"`
	Name                string                    `json:"name"`
	BuyerNumber         int                       `json:"buyer_number"`
	BuyerName           string                    `json:"buyer_name,omitempty"`
	Status              string                    `json:"status"`
	Archived            bool                      `json:"archived"`
	Enabled             bool                      `json:"enabled"`
	PeriodDays          int                       `json:"period_days"`
	ModelIDs            []string                  `json:"model_ids"`
	PeriodCount         int                       `json:"period_count"`
	CurrentPeriodNumber int                       `json:"current_period_number"`
	AllowanceUSD        string                    `json:"allowance_usd"`
	RemainingUSD        string                    `json:"remaining_usd"`
	PeriodStartsAt      *time.Time                `json:"period_starts_at,omitempty"`
	PeriodEndsAt        *time.Time                `json:"period_ends_at,omitempty"`
	ExpiresAt           *time.Time                `json:"expires_at"`
	DisabledAt          *time.Time                `json:"disabled_at,omitempty"`
	CreatedAt           time.Time                 `json:"created_at"`
	ConsumedUSD         string                    `json:"consumed_usd"`
	Requests            int64                     `json:"requests"`
	Models              []SellerSubscriptionUsage `json:"models"`
	Accounts            []SellerSubscriptionUsage `json:"accounts"`
}

// SellerSubscriptions is a seller's sold subscriptions, newest first.
type SellerSubscriptions struct {
	Subscriptions     []SellerSubscription `json:"subscriptions"`
	BuyerNamesVisible bool                 `json:"buyer_names_visible"`
	Truncated         bool                 `json:"truncated"`
}

// Seller subscription states. A subscription is archived once nothing is left
// to use: it was disabled, it expired, or its final period is used up.
const (
	SellerSubscriptionActive          = "active"
	SellerSubscriptionPeriodExhausted = "period_exhausted"
	SellerSubscriptionExhausted       = "exhausted"
	SellerSubscriptionExpired         = "expired"
	SellerSubscriptionDisabled        = "disabled"
)

func sellerSubscriptionStatus(item SellerSubscription, at time.Time) string {
	expired := item.ExpiresAt != nil && !item.ExpiresAt.After(at)
	switch {
	case !item.Enabled && expired:
		return SellerSubscriptionExpired
	case !item.Enabled && item.DisabledAt != nil && item.ExpiresAt != nil && !item.DisabledAt.Before(*item.ExpiresAt):
		return SellerSubscriptionExpired
	case !item.Enabled:
		return SellerSubscriptionDisabled
	case expired:
		return SellerSubscriptionExpired
	case billingPositive(item.RemainingUSD):
		return SellerSubscriptionActive
	case item.PeriodCount > 0 && item.CurrentPeriodNumber >= item.PeriodCount:
		return SellerSubscriptionExhausted
	default:
		return SellerSubscriptionPeriodExhausted
	}
}

// SellerSubscriptions lists the subscriptions bought from the seller's plans,
// with each one's current period, total consumption, and usage by model and
// by upstream account.
func (s *Store) SellerSubscriptions(ctx context.Context, sellerUserID string) (SellerSubscriptions, error) {
	result := SellerSubscriptions{Subscriptions: []SellerSubscription{}}
	if !validUUIDText(sellerUserID) {
		return result, fmt.Errorf("%w: invalid seller", ErrInvalid)
	}
	names, err := s.sellersSeeBuyerNames(ctx)
	if err != nil {
		return result, err
	}
	result.BuyerNamesVisible = names
	at := s.now().UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT s.id::text, p.id::text, p.name, s.name,
			COALESCE((SELECT min(ms.buyer_number) FROM marketplace_sales ms WHERE ms.subscription_id = s.id),
				(SELECT min(ms.buyer_number) FROM marketplace_sales ms WHERE ms.seller_user_id = $1 AND ms.buyer_user_id = s.user_id), 0),
			COALESCE(NULLIF(u.display_name,''), u.username),
			s.enabled, s.period_days, s.model_ids, COALESCE(s.period_count,0), COALESCE(s.current_period_number,0),
			COALESCE(cp.allowance_usd, s.allowance_usd)::text, COALESCE(cp.remaining_usd, 0)::numeric(30,12)::text,
			cp.starts_at, cp.ends_at, s.expires_at, s.disabled_at, s.created_at
		FROM billing_subscriptions s
		JOIN billing_plans p ON p.id = s.source_plan_id
		JOIN users u ON u.id = s.user_id
		LEFT JOIN billing_subscription_periods cp ON cp.id = s.current_period_id
		WHERE p.seller_user_id = $1
		ORDER BY s.created_at DESC, s.id DESC
		LIMIT $2`, sellerUserID, maxSellerSubscriptions+1)
	if err != nil {
		return result, mapDBError("list seller subscriptions", err)
	}
	index := map[string]int{}
	for rows.Next() {
		var item SellerSubscription
		var buyerName string
		var models []byte
		var starts, ends, expires, disabled sql.NullTime
		if err := rows.Scan(&item.ID, &item.PlanID, &item.PlanName, &item.Name, &item.BuyerNumber, &buyerName,
			&item.Enabled, &item.PeriodDays, &models, &item.PeriodCount, &item.CurrentPeriodNumber,
			&item.AllowanceUSD, &item.RemainingUSD, &starts, &ends, &expires, &disabled, &item.CreatedAt); err != nil {
			_ = rows.Close()
			return result, fmt.Errorf("scan seller subscription: %w", err)
		}
		if len(result.Subscriptions) == maxSellerSubscriptions {
			result.Truncated = true
			continue
		}
		if names {
			item.BuyerName = buyerName
		}
		item.ModelIDs = []string{}
		if err := json.Unmarshal(models, &item.ModelIDs); err != nil {
			_ = rows.Close()
			return result, fmt.Errorf("decode seller subscription models: %w", err)
		}
		item.PeriodStartsAt, item.PeriodEndsAt = nullTimePtr(starts), nullTimePtr(ends)
		item.ExpiresAt, item.DisabledAt = nullTimePtr(expires), nullTimePtr(disabled)
		item.CreatedAt = item.CreatedAt.UTC()
		item.Status = sellerSubscriptionStatus(item, at)
		item.Archived = item.Status == SellerSubscriptionExhausted || item.Status == SellerSubscriptionExpired ||
			item.Status == SellerSubscriptionDisabled
		item.ConsumedUSD = "0.000000000000"
		item.Models, item.Accounts = []SellerSubscriptionUsage{}, []SellerSubscriptionUsage{}
		index[item.ID] = len(result.Subscriptions)
		result.Subscriptions = append(result.Subscriptions, item)
	}
	if err := rows.Close(); err != nil {
		return result, fmt.Errorf("close seller subscriptions: %w", err)
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("iterate seller subscriptions: %w", err)
	}
	if len(index) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(index))
	for id := range index {
		ids = append(ids, id)
	}
	for _, group := range []struct {
		key, label, provider string
		accounts             bool
	}{
		{key: `COALESCE(l.model,'')`, label: `COALESCE(l.model,'')`, provider: `''`},
		{key: `COALESCE(l.upstream_account_id,'')`,
			label:    `COALESCE(NULLIF(ua.alias,''),NULLIF(ua.display_name,''),NULLIF(ua.masked_email,''),l.upstream_account_id,'')`,
			provider: `COALESCE(ua.provider,'')`, accounts: true},
	} {
		// #nosec G202 -- the grouping expressions are fixed column expressions; values are bound parameters.
		usageRows, err := s.db.QueryContext(ctx, `WITH charged AS (
				SELECT sp.subscription_id, a.request_id, sum(a.amount_usd) amount
				FROM billing_charge_allocations a
				JOIN billing_subscription_periods sp ON sp.id = a.subscription_period_id
				WHERE a.source_type = 'subscription' AND sp.subscription_id = ANY($1::uuid[])
				GROUP BY 1, 2)
			SELECT c.subscription_id::text, `+group.key+`, `+group.label+`, `+group.provider+`, count(*),
				COALESCE(sum(l.input_tokens),0), COALESCE(sum(l.output_tokens),0), sum(c.amount)::numeric(30,12)::text
			FROM charged c
			JOIN billing_ledger_entries l ON l.request_id = c.request_id AND l.entry_type = 'usage_charge'
			LEFT JOIN upstream_accounts ua ON ua.id = l.upstream_account_id
			GROUP BY 1, 2, 3, 4 ORDER BY 1, 8 DESC, 2`, ids)
		if err != nil {
			return result, mapDBError("aggregate seller subscription usage", err)
		}
		for usageRows.Next() {
			var id string
			var usage SellerSubscriptionUsage
			if err := usageRows.Scan(&id, &usage.Key, &usage.Label, &usage.Provider, &usage.Requests,
				&usage.InputTokens, &usage.OutputTokens, &usage.ChargedUSD); err != nil {
				_ = usageRows.Close()
				return result, fmt.Errorf("scan seller subscription usage: %w", err)
			}
			position, ok := index[id]
			if !ok {
				continue
			}
			item := &result.Subscriptions[position]
			if group.accounts {
				item.Accounts = append(item.Accounts, usage)
				continue
			}
			item.Models = append(item.Models, usage)
			item.Requests += usage.Requests
			if item.ConsumedUSD, err = billingAdd(item.ConsumedUSD, usage.ChargedUSD); err != nil {
				_ = usageRows.Close()
				return result, err
			}
		}
		if err := usageRows.Close(); err != nil {
			return result, fmt.Errorf("close seller subscription usage: %w", err)
		}
		if err := usageRows.Err(); err != nil {
			return result, fmt.Errorf("iterate seller subscription usage: %w", err)
		}
	}
	return result, nil
}

func nullTimePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time.UTC()
	return &t
}
