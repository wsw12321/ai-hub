package server

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wsw/codex-gateway/internal/config"
	"github.com/wsw/codex-gateway/internal/httpx"
	proxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/security"
	"github.com/wsw/codex-gateway/internal/store"
)

const discoveryAPIID = "1111111111111111"
const discoveryModel = "gpt-6.1-sol"

type mixedDiscoveryFixture struct {
	s          *Server
	prepared   preparedAPIRequest
	options    proxy.ForwardOptions
	logs       bytes.Buffer
	selections atomic.Int32
	preferAPI  atomic.Bool
	apiCalls   atomic.Int32
}

// Exercise real routing and exact weighted selection with synthetic SQL rows.
// Both accounts have 100 slots; API weight=1/cost=100, OAuth weight=1e6/cost=1.
func newMixedDiscoveryFixture(t *testing.T, transport quotaRoundTripFunc) *mixedDiscoveryFixture {
	t.Helper()
	key := []byte(strings.Repeat("k", 32))
	ciphertext, err := security.EncryptSupplierKey(key, discoveryAPIID, "fixture-api-key")
	if err != nil {
		t.Fatal(err)
	}
	f := &mixedDiscoveryFixture{}
	db := sql.OpenDB(statusTestConnector{conn: &statusTestConn{query: func(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "FROM model_suppliers m") {
			return &responsesWebSocketTestRows{columns: []string{"id", "provider", "base", "cipher", "models", "enabled", "revision"}, values: [][]driver.Value{{discoveryAPIID, "codex", "https://gateway.example/v1", ciphertext, []byte(`["` + discoveryModel + `"]`), true, int64(1)}}}, nil
		}
		if strings.Contains(query, "FROM billing_subscriptions s") {
			return &responsesWebSocketTestRows{columns: []string{"id", "active", "plan", "seller", "mode", "ack"}}, nil
		}
		selecting := strings.Contains(query, "COALESCE(a.allocation_weight, 1)")
		start, columns := 1, []string{"id", "limit"}
		if selecting {
			start, columns = 3, []string{"id", "weight", "cost"}
			f.selections.Add(1)
		}
		if !strings.Contains(query, "WITH candidates(id)") {
			return nil, fmt.Errorf("unexpected query: %s", query)
		}
		var rows [][]driver.Value
		for _, arg := range args[start : len(args)-1] {
			id := arg.Value.(string)
			if id != discoveryAPIID && id != discoveryOAuthID {
				return nil, fmt.Errorf("unexpected account %s", id)
			}
			if selecting {
				weight, cost := int64(1), "100"
				if id == discoveryOAuthID {
					weight, cost = 1000000, "1"
				}
				if f.preferAPI.Load() && id == discoveryAPIID {
					weight = 2000000000
				}
				rows = append(rows, []driver.Value{id, weight, cost})
			} else {
				rows = append(rows, []driver.Value{id, int64(100)})
			}
		}
		return &responsesWebSocketTestRows{columns: columns, values: rows}, nil
	}}})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	publicURL, _ := url.Parse("https://gateway.example")
	f.s = &Server{store: store.New(db), config: config.Config{SuppliersEnabled: true, APIKeyEncryptionKey: key, PublicURL: publicURL}, logger: slog.New(slog.NewJSONHandler(&f.logs, nil)), mux: http.NewServeMux(), upstream: discoveryClient(transport)}
	f.s.mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		f.apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"model":%q,"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}`, discoveryModel)
	})
	payload := `{"model":"` + discoveryModel + `","input":"synthetic"}`
	f.prepared = preparedAPIRequest{model: discoveryModel, upstreamPath: "/v1/responses", body: &countingBody{replayBytes: int64(len(payload)), replay: func() io.Reader { return strings.NewReader(payload) }}}
	f.options = proxy.ForwardOptions{UserID: "00000000-0000-0000-0000-000000000003", AffinityScope: "fixture-scope"}
	f.s.supplierRuntime.bind(f.bindingKey("same-thread"), discoveryAPIID, time.Now().Add(-6*time.Hour))
	return f
}

func (f *mixedDiscoveryFixture) bindingKey(thread string) string {
	header := http.Header{"Thread-Id": {thread}}
	return "codex:" + discoveryModel + ":" + mixedConversation(header, f.prepared.body, f.options.AffinityScope)
}

func (f *mixedDiscoveryFixture) invoke(ctx context.Context, thread string, official func() (proxy.Result, *proxy.Failure)) (proxy.Result, *proxy.Failure) {
	var result proxy.Result
	var failure *proxy.Failure
	r := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", nil)
	r.Header.Set("Thread-Id", thread)
	httpx.RequestContext(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var handled bool
		result, failure, handled = f.s.forwardMixed(w, r, f.prepared, "codex", f.options, func(_ http.ResponseWriter, _ *http.Request, o proxy.ForwardOptions) (proxy.Result, *proxy.Failure) {
			if len(o.Groups) != 1 || len(o.Groups[0].AccountIDs) != 1 || o.Groups[0].AccountIDs[0] != discoveryOAuthID {
				return proxy.Result{}, &proxy.Failure{Status: 400, Code: "unexpected_test_scope"}
			}
			return official()
		})
		if !handled {
			failure = &proxy.Failure{Status: 400, Code: "test_not_handled"}
		}
	})).ServeHTTP(httptest.NewRecorder(), r)
	return result, failure
}

func TestMixedDiscoveryPreservesWeightedSelectionAndFallback(t *testing.T) {
	for _, scenario := range []string{"healthy", "slow_list", "timeout", "list_503", "invalid_response", "empty", "dispatch_rejected"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				listings := 0
				f := newMixedDiscoveryFixture(t, func(r *http.Request) (*http.Response, error) {
					listings++
					if listings == 1 {
						switch scenario {
						case "slow_list":
							time.Sleep(1200 * time.Millisecond)
						case "timeout":
							<-r.Context().Done()
							return nil, r.Context().Err()
						case "list_503":
							return discoveryResponse(503, `{"error":"account_status_unavailable"}`), nil
						case "invalid_response":
							return discoveryResponse(200, `{"accounts":"credential_canary"}`), nil
						case "empty":
							return discoveryResponse(200, `{"accounts":[]}`), nil
						}
					}
					return discoveryResponse(200, discoveryAccountJSON), nil
				})
				officialCalls := 0
				official := func() (proxy.Result, *proxy.Failure) {
					officialCalls++
					if scenario == "dispatch_rejected" {
						return proxy.Result{}, &proxy.Failure{Status: 429, Code: "upstream_concurrency_exceeded"}
					}
					return proxy.Result{UpstreamAccountID: discoveryOAuthID}, nil
				}
				result, failure := f.invoke(context.Background(), "same-thread", official)
				expected := discoveryAPIID
				if scenario == "healthy" || scenario == "slow_list" {
					expected = discoveryOAuthID
				}
				if failure != nil || result.UpstreamAccountID != expected {
					t.Fatalf("selected=%s failure=%+v", result.UpstreamAccountID, failure)
				}
				if bound := f.s.supplierRuntime.binding(f.bindingKey("same-thread"), time.Now()); bound != expected {
					t.Fatalf("binding=%s want=%s", bound, expected)
				}
				before := f.selections.Load()
				// The next read recovers, but a successful fallback still rebinds normally.
				result, failure = f.invoke(context.Background(), "same-thread", official)
				if failure != nil || result.UpstreamAccountID != expected || f.selections.Load() != before || listings != 2 {
					t.Fatalf("follow-up=%s failure=%+v selections=%d queries=%d", result.UpstreamAccountID, failure, f.selections.Load(), listings)
				}
				logs := f.logs.String()
				if expected == discoveryAPIID {
					stage := "discovery"
					if scenario == "dispatch_rejected" {
						stage = "official_dispatch"
					}
					if !strings.Contains(logs, `"msg":"mixed routing supplier fallback"`) || !strings.Contains(logs, `"stage":"`+stage+`"`) || strings.Contains(logs, `"request_id":""`) || strings.Contains(logs, `"query_id":""`) {
						t.Fatalf("missing fallback trace: %s", logs)
					}
				} else if f.apiCalls.Load() != 0 || officialCalls != 2 {
					t.Fatalf("API calls=%d OAuth calls=%d", f.apiCalls.Load(), officialCalls)
				}
				if strings.Contains(logs, "credential_canary") || strings.Contains(logs, "fixture-api-key") {
					t.Fatalf("sensitive diagnostic: %s", logs)
				}
			})
		})
	}
}

func TestParallelMixedDiscoveryKeepsDominantOAuthCandidate(t *testing.T) {
	for _, batch := range []int{8, 32} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var listings atomic.Int32
				f := newMixedDiscoveryFixture(t, func(*http.Request) (*http.Response, error) {
					listings.Add(1)
					time.Sleep(1200 * time.Millisecond)
					return discoveryResponse(200, discoveryAccountJSON), nil
				})
				release := make(chan struct{})
				started := make(chan struct{}, batch)
				finished := make(chan error, batch)
				for i := 0; i < batch; i++ {
					go func() {
						result, failure := f.invoke(context.Background(), "same-thread", func() (proxy.Result, *proxy.Failure) {
							started <- struct{}{}
							<-release
							return proxy.Result{UpstreamAccountID: discoveryOAuthID}, nil
						})
						var err error
						if failure != nil || result.UpstreamAccountID != discoveryOAuthID {
							err = fmt.Errorf("selected=%s failure=%+v", result.UpstreamAccountID, failure)
						}
						finished <- err
					}()
				}
				// Keep all dispatches in flight: costs and binding cannot change mid-batch.
				for i := 0; i < batch; i++ {
					select {
					case <-started:
					case err := <-finished:
						t.Fatalf("request ended before OAuth dispatch: %v", err)
					}
				}
				if f.apiCalls.Load() != 0 || listings.Load() != 1 || f.selections.Load() != int32(batch) {
					t.Fatalf("API calls=%d queries=%d weighted selections=%d", f.apiCalls.Load(), listings.Load(), f.selections.Load())
				}
				close(release)
				for i := 0; i < batch; i++ {
					if err := <-finished; err != nil {
						t.Fatal(err)
					}
				}
				// A later request must read new weights rather than reuse any decision.
				f.preferAPI.Store(true)
				result, failure := f.invoke(context.Background(), "new-thread", func() (proxy.Result, *proxy.Failure) { return proxy.Result{UpstreamAccountID: discoveryOAuthID}, nil })
				if failure != nil || result.UpstreamAccountID != discoveryAPIID || listings.Load() != 2 {
					t.Fatalf("new weights ignored: selected=%s failure=%+v queries=%d", result.UpstreamAccountID, failure, listings.Load())
				}
			})
		})
	}
}

func TestMixedDiscoveryCancellationStopsDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		release := make(chan struct{})
		f := newMixedDiscoveryFixture(t, func(*http.Request) (*http.Response, error) {
			cancel()
			<-release
			return discoveryResponse(200, discoveryAccountJSON), nil
		})
		officialCalls := 0
		_, failure := f.invoke(ctx, "same-thread", func() (proxy.Result, *proxy.Failure) { officialCalls++; return proxy.Result{}, nil })
		if failure == nil || failure.Code != "client_disconnected" || f.apiCalls.Load() != 0 || officialCalls != 0 {
			t.Fatalf("canceled dispatch: failure=%+v API=%d OAuth=%d", failure, f.apiCalls.Load(), officialCalls)
		}
		close(release)
		synctest.Wait()
	})
}
