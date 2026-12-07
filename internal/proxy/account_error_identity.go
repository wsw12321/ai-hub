package proxy

import (
	"context"
	"net/http"
	"time"

	"github.com/wsw/codex-gateway/internal/cpalogs"
)

// AccountErrorIdentity contains plugin-private fields used to attribute
// retained CPA diagnostics. Never expose the credential filename to browsers.
type AccountErrorIdentity struct {
	AccountID    string    `json:"account_id"`
	Provider     string    `json:"provider"`
	AuthFile     string    `json:"auth_file"`
	ValidSince   time.Time `json:"valid_since"`
	CurrentError string    `json:"current_error,omitempty"`
}

func (c *Client) AccountErrorIdentity(ctx context.Context, id string) (AccountErrorIdentity, error) {
	var result AccountErrorIdentity
	if c == nil || !upstreamAccountPattern.MatchString(id) {
		return result, &InternalAPIError{StatusCode: http.StatusServiceUnavailable, Code: "provider_account_unavailable"}
	}
	if err := c.accountJSON(ctx, http.MethodGet, id+"/error-identity", &result); err != nil {
		return AccountErrorIdentity{}, err
	}
	provider := c.AccountProvider()
	if c.anthropic {
		// CPA's execution logs use the upstream provider name.
		provider = "claude"
	}
	if result.AccountID != id || result.Provider != provider || result.ValidSince.IsZero() ||
		!cpalogs.ValidAuthFile(result.AuthFile) || len(result.CurrentError) > 4096 {
		return AccountErrorIdentity{}, &InternalAPIError{StatusCode: http.StatusBadGateway, Code: "sidecar_invalid_response"}
	}
	return result, nil
}
