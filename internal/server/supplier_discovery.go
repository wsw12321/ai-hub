package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
)

const officialDiscoveryTimeout = 5 * time.Second

type officialDiscovery struct {
	ids     []string
	queryID string
	outcome string
	code    string
	status  int
}

// Share only an in-flight read, never permissions, weights or a completed
// snapshot. Cancellation belongs to each waiter; the shared read has its own
// bounded lifetime so a disconnected leader cannot remove OAuth for others.
func (s *Server) officialCandidates(ctx context.Context, provider string) officialDiscovery {
	if ctx.Err() != nil {
		return canceledDiscovery(ctx)
	}
	client := s.mixedClient(provider)
	if client == nil {
		return officialDiscovery{outcome: "unavailable", code: "sidecar_unavailable"}
	}
	key := fmt.Sprintf("%p:%s", client, provider)
	pending := s.officialDiscoveries.DoChan(key, func() (any, error) {
		queryCtx, cancel := context.WithTimeout(context.Background(), officialDiscoveryTimeout)
		defer cancel()
		start := time.Now()
		result := officialDiscovery{queryID: uuid.NewString(), outcome: "empty", code: "no_available_official_accounts"}
		accounts, err := client.ListUpstreamAccounts(queryCtx)
		if err != nil {
			result.outcome, result.code = "unavailable", "sidecar_unavailable"
			var apiErr *gatewayproxy.InternalAPIError
			if errors.As(err, &apiErr) {
				result.code, result.status = apiErr.SafeCode(), apiErr.StatusCode
				result.outcome = "http_error"
			}
			switch {
			case queryCtx.Err() == context.DeadlineExceeded || result.code == "sidecar_timeout":
				result.outcome, result.code = "timeout", "sidecar_timeout"
			case result.code == "sidecar_invalid_response":
				result.outcome = "invalid_response"
			case result.code == "sidecar_unavailable":
				result.outcome = "unavailable"
			}
		} else {
			for _, account := range accounts {
				if account.Status == "available" && upstreamAccountSourceStatusKnown(account) {
					result.ids = append(result.ids, account.ID)
				}
			}
			if len(result.ids) > 0 {
				result.outcome, result.code = "available", ""
			}
		}
		if s.logger != nil {
			level := slog.LevelInfo
			if err != nil {
				level = slog.LevelWarn
			}
			s.logger.Log(queryCtx, level, "mixed routing official discovery", "query_id", result.queryID,
				"provider", provider, "duration_ms", time.Since(start).Milliseconds(),
				"outcome", result.outcome, "code", result.code, "status", result.status, "candidate_count", len(result.ids))
		}
		return result, nil
	})
	select {
	case <-ctx.Done():
		return canceledDiscovery(ctx)
	case shared := <-pending:
		if ctx.Err() != nil {
			return canceledDiscovery(ctx)
		}
		result := shared.Val.(officialDiscovery)
		result.ids = slices.Clone(result.ids)
		return result
	}
}

func canceledDiscovery(ctx context.Context) officialDiscovery {
	result := officialDiscovery{outcome: "caller_canceled", code: "client_disconnected"}
	if ctx.Err() == context.DeadlineExceeded {
		result.outcome, result.code = "caller_timeout", "upstream_timeout"
	}
	return result
}

// Provider error codes may contain arbitrary identifiers. Only gateway-owned
// constants belong in routing diagnostics, even when the code is valid JSON.
func officialDispatchLogCode(code string) string {
	switch code {
	case "upstream_concurrency_exceeded", "upstream_allocation_unavailable", "upstream_rate_limited",
		"upstream_access_protocol_unavailable", "upstream_reauthentication_required", "upstream_egress_protocol_unavailable",
		"upstream_unavailable", "upstream_timeout", "client_disconnected":
		return code
	default:
		return "upstream_request_failed"
	}
}
