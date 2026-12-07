package cpalogs

import "testing"

func TestSafeReason(t *testing.T) {
	const hidden = "该报错没有可安全展示的具体原因"
	for _, tc := range []struct{ name, raw, want string }{
		{"no current error", " \n", ""},
		{"quota", `status 429: {"error":{"type":"usage_limit_reached","message":"restricted content from caller","resets_in_seconds":3600}}`, "usage_limit_reached · resets_in_seconds=3600"},
		{"oauth", `{"error":"invalid_grant","error_description":"refresh token expired for a@example.org"}`, "invalid_grant · refresh token expired"},
		{"google status", `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"project=secret exceeded"}}`, "HTTP 429 · resource_exhausted"},
		{"google billing denial", `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"BILLING_DISABLED","metadata":{"project":"secret"}}]}}`, "HTTP 403 · permission_denied · billing_disabled"},
		{"unknown fields", `{"prompt":"unexpected EOF","authorization":"Bearer secret","error":{"field":"invalid_grant","message":"sk-private"}}`, hidden},
		{"current status", "unauthorized (refresh token invalid)", "unauthorized · refresh token invalid"},
		{"network", "Post https://u:pass@internal: dial tcp 127.0.0.1:443: connection refused", "connection refused"},
		{"deduplication", "500 Internal Server Error: upstream timeout\nupstream timeout token=secret", "internal server error · upstream timeout"},
		{"truncated JSON", `{"error":{"code":"refresh_token_reused","message":"Bearer secret ...`, "refresh_token_reused"},
		{"opaque error", "some confidential client prompt\nsecond line", hidden},
		{"opaque code", `{"error":{"code":"private_customer_ticket","retry_after":129}}`, hidden},
		{"retry hint", `{"type":"rate_limit_exceeded","retry_after":62}`, "rate_limit_exceeded · retry_after=62"},
		{"invalid delay", `{"error":{"status":"unauthenticated","retry_after":170000000000}}`, "unauthenticated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SafeReason(tc.raw); got != tc.want {
				t.Fatalf("SafeReason() = %q, want %q", got, tc.want)
			}
		})
	}
}
