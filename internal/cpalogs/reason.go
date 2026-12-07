package cpalogs

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CPA's diagnostic may contain an upstream response, including reflected
// request text or credential names. Only these literal diagnostics and bounded HTTP status codes and
// retry hints may cross the account boundary.
var knownReason = regexp.MustCompile(`\b(` + strings.Join([]string{
	"refresh_token_reused|refresh_token_revoked|refresh_token_invalidated|refresh_token_expired|token_revoked|invalid_grant|invalid_client|invalid_api_key|invalid_token",
	"refresh token invalid|refresh token revoked|refresh token expired|access token expired|token expired|token has expired",
	"account_deactivated|account_disabled|account_on_hold|account_not_found|workspace_deactivated|billing_disabled|api_key_invalid|tos_violation|validation_required|cloudflare challenge|sign_in_required|auth_disabled",
	"workspace_member_usage_limit_reached|workspace_owner_usage_limit_reached|usage_limit_reached|rate_limit_exceeded|insufficient_quota",
	"resource_exhausted|rate_limit_error|rate limit exceeded|too many requests|quota exceeded|quota exhausted|payment_required|credit balance is too low",
	"model_not_found|model_not_supported|unsupported_model|not_found|context_length_exceeded|invalid_request_error",
	"authentication_error|permission_error|permission_denied|unauthenticated|access_denied|unauthorized|forbidden",
	"overloaded_error|overloaded|server_error|api_error|internal_server_error|internal server error|transient upstream error|service unavailable|bad gateway|gateway timeout",
	"proxy_authentication_failed|proxy_connect_failed|connection refused|connection reset by peer|connection reset|network is unreachable|no route to host",
	"no such host|dns_failure|tls handshake timeout|certificate has expired|certificate signed by unknown authority",
	"context deadline exceeded|i/o timeout|upstream timeout|unexpected eof|eof|request failed",
}, "|") + `)\b`)

// A CPA warning can end partway through its JSON excerpt. Complete scalar
// error codes before the cut still identify the cause; the rest is untrusted.
var partialCode = regexp.MustCompile(`"(?:code|type|status|error)"\s*:\s*"([A-Za-z_]{2,64})"`)

type errorFields struct {
	Error       json.RawMessage `json:"error"`
	Code        json.RawMessage `json:"code"`
	Type        string          `json:"type"`
	Status      string          `json:"status"`
	Message     string          `json:"message"`
	Description string          `json:"error_description"`
	ResetsIn    json.Number     `json:"resets_in_seconds"`
	RetryAfter  json.Number     `json:"retry_after"`
	Details     []struct {
		Reason string `json:"reason"`
	} `json:"details"`
}

// SafeReason extracts the diagnostic signals shared by the history, clipboard
// and download views. An empty source means no current error.
func SafeReason(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) > 4096 {
		raw = raw[:4096]
	}
	var signals []string
	if start := strings.IndexByte(raw, '{'); start >= 0 {
		// Executors can prefix the JSON with a status and append log fields.
		signals = collectReasonSignals(signals, raw[:start])
		signals = collectStructuredReason(signals, raw[start:])
	} else {
		signals = collectReasonSignals(signals, raw)
	}
	if len(signals) == 0 {
		return "该报错没有可安全展示的具体原因"
	}
	return strings.Join(signals, " · ")
}

func collectReasonSignals(signals []string, text string) []string {
	for _, match := range knownReason.FindAllString(strings.ToLower(text), 8) {
		if len(signals) < 4 && !slices.Contains(signals, match) {
			signals = append(signals, match)
		}
	}
	return signals
}

func collectStructuredReason(signals []string, raw string) []string {
	var fields errorFields
	if json.NewDecoder(strings.NewReader(raw)).Decode(&fields) != nil {
		for _, field := range partialCode.FindAllStringSubmatch(raw, 8) {
			signals = collectReasonSignals(signals, field[1])
		}
		return signals
	}

	var nested errorFields
	var oauthCode string
	if len(fields.Error) != 0 && fields.Error[0] == '{' && json.Unmarshal(fields.Error, &nested) == nil {
		fields = nested
	} else if json.Unmarshal(fields.Error, &oauthCode) == nil {
		signals = collectReasonSignals(signals, oauthCode)
	}

	var code string
	if status, err := strconv.Atoi(string(fields.Code)); err == nil && status >= 400 && status <= 599 {
		signals = append(signals, "HTTP "+strconv.Itoa(status))
	} else {
		_ = json.Unmarshal(fields.Code, &code)
	}
	for _, text := range []string{code, fields.Type, fields.Status, fields.Description, fields.Message} {
		signals = collectReasonSignals(signals, text)
	}
	for _, detail := range fields.Details {
		signals = collectReasonSignals(signals, detail.Reason)
	}
	if len(signals) > 0 {
		signals = appendRetryHint(signals, "resets_in_seconds", fields.ResetsIn)
		signals = appendRetryHint(signals, "retry_after", fields.RetryAfter)
	}
	return signals
}

func appendRetryHint(signals []string, name string, value json.Number) []string {
	if seconds, err := value.Int64(); err == nil && seconds >= 0 && seconds <= 31*24*60*60 {
		return append(signals, name+"="+strconv.FormatInt(seconds, 10))
	}
	return signals
}
