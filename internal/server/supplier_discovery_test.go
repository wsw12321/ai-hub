package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	proxy "github.com/wsw/codex-gateway/internal/proxy"
)

const discoveryOAuthID = "2222222222222222"
const discoveryAccountJSON = `{"accounts":[{"id":"2222222222222222","masked_email":"o***@example.com","plan":"plus","status":"available","cliproxy_status":"active","gateway_manual_status":"enabled","gateway_quota_status":"available","last_synced_at":"2026-11-01T00:00:00Z"}]}`

func discoveryResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func discoveryClient(transport quotaRoundTripFunc) *proxy.Client {
	base, _ := url.Parse("http://cpa.example")
	return withManagement(proxy.NewWithHTTPClient(base, "test-key", &http.Client{Transport: transport}))
}

func TestOfficialDiscoverySharesOnlyInFlightResults(t *testing.T) {
	for _, batch := range []int{8, 32} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				release := make(chan struct{})
				var logs bytes.Buffer
				s := &Server{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
				s.upstream = discoveryClient(func(*http.Request) (*http.Response, error) {
					calls.Add(1)
					<-release
					return discoveryResponse(200, discoveryAccountJSON), nil
				})
				results := make(chan officialDiscovery, batch)
				for i := 0; i < batch; i++ {
					go func() { results <- s.officialCandidates(context.Background(), "codex") }()
				}
				synctest.Wait()
				if calls.Load() != 1 {
					t.Fatalf("list queries=%d, want 1", calls.Load())
				}
				close(release)
				first := <-results
				if first.outcome != "available" || len(first.ids) != 1 {
					t.Fatalf("first=%+v", first)
				}
				first.ids[0] = "modified-by-caller"
				for i := 1; i < batch; i++ {
					got := <-results
					if got.queryID != first.queryID || got.outcome != "available" || len(got.ids) != 1 || got.ids[0] != discoveryOAuthID {
						t.Fatalf("shared result=%+v", got)
					}
				}
				next := s.officialCandidates(context.Background(), "codex")
				if calls.Load() != 2 || next.queryID == first.queryID || next.ids[0] != discoveryOAuthID {
					t.Fatalf("completed result cached: calls=%d result=%+v", calls.Load(), next)
				}
				if strings.Count(logs.String(), `"msg":"mixed routing official discovery"`) != 2 {
					t.Fatalf("expected one diagnostic per query: %s", logs.String())
				}
			})
		})
	}
}

func TestOfficialDiscoveryWaiterCancellationIsIndependent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		s := &Server{upstream: discoveryClient(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			select {
			case <-release:
				return discoveryResponse(200, discoveryAccountJSON), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		canceled := make(chan officialDiscovery, 1)
		go func() { canceled <- s.officialCandidates(ctx, "codex") }()
		synctest.Wait() // the leader is inside the shared read
		other := make(chan officialDiscovery, 1)
		go func() { other <- s.officialCandidates(context.Background(), "codex") }()
		synctest.Wait()
		cancel()
		if got := <-canceled; got.outcome != "caller_canceled" {
			t.Fatalf("canceled=%+v", got)
		}
		close(release)
		if got := <-other; got.outcome != "available" || calls.Load() != 1 {
			t.Fatalf("other=%+v, queries=%d", got, calls.Load())
		}
		before := calls.Load()
		if got := s.officialCandidates(ctx, "codex"); got.outcome != "caller_canceled" || calls.Load() != before {
			t.Fatal("already canceled caller started a query")
		}
	})
}

func TestOfficialDiscoveryOutcomesAndFreshness(t *testing.T) {
	for _, test := range []struct {
		name                string
		status              int
		body, outcome, code string
	}{
		{"empty", 200, `{"accounts":[]}`, "empty", "no_available_official_accounts"},
		{"registry", 503, `{"error":"account_registry_unavailable"}`, "http_error", "sidecar_account_registry_unavailable"},
		{"status", 503, `{"error":"account_status_unavailable"}`, "http_error", "sidecar_account_status_unavailable"},
		{"unknown error", 503, `{"error":"credential_canary"}`, "http_error", "sidecar_request_failed"},
		{"malformed", 200, `{"accounts":"credential_canary"}`, "invalid_response", "sidecar_invalid_response"},
		{"timeout", 0, "", "timeout", "sidecar_timeout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				calls := 0
				s := &Server{logger: slog.New(slog.NewJSONHandler(&logs, nil)), upstream: discoveryClient(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls > 1 {
						return discoveryResponse(200, discoveryAccountJSON), nil
					}
					if test.status == 0 {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return discoveryResponse(test.status, test.body), nil
				})}
				start := time.Now()
				got := s.officialCandidates(context.Background(), "codex")
				if got.outcome != test.outcome || got.code != test.code || len(got.ids) != 0 || got.queryID == "" {
					t.Fatalf("result=%+v", got)
				}
				if test.status == 0 && time.Since(start) != 5*time.Second {
					t.Fatalf("deadline=%v", time.Since(start))
				}
				if got = s.officialCandidates(context.Background(), "codex"); got.outcome != "available" || calls != 2 {
					t.Fatalf("failure/empty cached: %+v", got)
				}
				if strings.Contains(logs.String(), "credential_canary") || strings.Contains(logs.String(), "test-key") {
					t.Fatalf("sensitive diagnostic: %s", logs.String())
				}
			})
		})
	}
}

func TestOfficialDiscoverySeparatesProvidersAndClients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		transport := func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			<-release
			return discoveryResponse(200, discoveryAccountJSON), nil
		}
		s := &Server{upstream: discoveryClient(transport)}
		s.anthropic = s.upstream // even a shared transport/client must keep providers separate
		results := make(chan officialDiscovery, 3)
		go func() { results <- s.officialCandidates(context.Background(), "codex") }()
		go func() { results <- s.officialCandidates(context.Background(), "anthropic") }()
		synctest.Wait()
		s.upstream = discoveryClient(transport) // replacement CPA must not join the old instance
		go func() { results <- s.officialCandidates(context.Background(), "codex") }()
		synctest.Wait()
		if calls.Load() != 3 {
			t.Fatalf("separate queries=%d", calls.Load())
		}
		close(release)
		for i := 0; i < 3; i++ {
			<-results
		}
	})
}

func TestOfficialDispatchDiagnosticRejectsArbitraryCodes(t *testing.T) {
	if officialDispatchLogCode("credential_canary") != "upstream_request_failed" {
		t.Fatal("provider code reached diagnostics")
	}
}
