package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"

	decimal "github.com/wsw/codex-gateway/internal/billing"
)

type billingChannelCharge struct {
	fundingChannel
	AmountUSD string `json:"amount_usd"`
}

func fundingChannelSnapshot(sources []BillingFundingSource, restricted []restrictedSubscription, layers []fundingLayer) map[string]fundingChannel {
	channels := make(map[string]fundingChannel)
	for _, source := range sources {
		if source.channel.ID != "" {
			channels[source.PeriodID] = source.channel
		}
	}
	restrictedChannels := make(map[string]fundingChannel)
	for _, subscription := range restricted {
		if subscription.source.channel.ID != "" {
			restrictedChannels[subscription.source.PeriodID] = subscription.source.channel
		}
	}
	for _, layer := range layers {
		if channel, ok := restrictedChannels[layer.subscriptionPeriodID]; ok {
			channels[layer.subscriptionPeriodID] = channel
		}
	}
	return channels
}

func readFundingChannelSnapshot(ctx context.Context, tx *sql.Tx, requestID string) (map[string]fundingChannel, error) {
	present, err := billingChannelSchema(ctx, tx)
	if err != nil || !present {
		return nil, err
	}
	var body []byte
	if err := tx.QueryRowContext(ctx, `SELECT channel_snapshot FROM billing_reservations WHERE request_id=$1`, requestID).Scan(&body); err != nil {
		return nil, mapDBError("read billing channel snapshot", err)
	}
	var channels map[string]fundingChannel
	if err := json.Unmarshal(body, &channels); err != nil {
		return nil, fmt.Errorf("decode billing channel snapshot: %w", err)
	}
	return channels, nil
}

// debitBillingSource consumes part of the exact model-priced cost. A capped
// debit covers its allowance divided by the channel multiplier. A source
// that can pay its rounded charge covers the entire remaining cost.
func debitBillingSource(remaining *big.Rat, availableUSD string, channel fundingChannel) (string, error) {
	available, err := billingRat(availableUSD)
	if err != nil {
		return "", err
	}
	if available.Sign() == 0 {
		return available.FloatString(decimal.AmountScale), nil
	}
	multiplier := "1"
	if channel.ID != "" {
		multiplier, err = decimal.ParseMultiplier(channel.Multiplier)
		if err != nil {
			return "", fmt.Errorf("parse billing channel multiplier: %w", err)
		}
	}
	factor, _ := new(big.Rat).SetString(multiplier)
	due := new(big.Rat).Mul(remaining, factor)
	// At half the smallest ledger unit, the charge rounds up. Comparing
	// before rounding also allows a capped debit when the exact due exceeds
	// the range of a ledger amount.
	roundsAboveAvailable := new(big.Rat).Add(available, big.NewRat(1, 2_000_000_000_000))
	if due.Cmp(roundsAboveAvailable) < 0 {
		remaining.SetInt64(0)
		return decimal.RoundAmount(due)
	}
	covered := new(big.Rat).Quo(available, factor)
	remaining.Sub(remaining, covered)
	return available.FloatString(decimal.AmountScale), nil
}
