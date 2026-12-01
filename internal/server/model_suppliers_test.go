package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/egress"
	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
)

func TestDiscoverSupplierModels(t *testing.T) {
	for _, test := range []struct {
		provider, path, header, secret, listing string
		status                                  int
		fallback, failed                        bool
	}{
		{"codex", "/v1/models", "Authorization", "Bearer test-key", `{"data":[{"id":"expensive-unpriced"},{"id":"model-a"}]}`, 200, false, false},
		{"anthropic", "/v1/models", "X-Api-Key", "test-key", `{"data":[{"id":"model-a"}]}`, 200, false, false},
		{"antigravity", "/v1beta/models", "X-Goog-Api-Key", "test-key", `{"models":[{"name":"models/model-a","supportedGenerationMethods":["generateContent"]}]}`, 200, false, false},
		{"codex", "/v1/models", "Authorization", "Bearer test-key", `{"data":[{"id":"not-priced"}]}`, 200, true, false},
		{"codex", "/v1/models", "Authorization", "Bearer test-key", `{}`, 404, true, false},
		{"codex", "/v1/models", "Authorization", "Bearer test-key", `{}`, 401, false, true},
		{"codex", "/v1/models", "Authorization", "Bearer test-key", `{}`, 302, false, true},
	} {
		t.Run(fmt.Sprint(test.provider, "-", test.status, "-", test.fallback), func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != test.path || r.Header.Get(test.header) != test.secret {
					t.Error("incorrect discovery request")
				}
				w.Header().Set("Content-Type", "application/json")
				if test.status == 302 {
					w.Header().Set("Location", "/never")
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.listing)
			}))
			defer remote.Close()
			base, _ := url.Parse(remote.URL + "/" + supplierVersion(test.provider))
			models, fallback, err := discoverSupplierModels(t.Context(), supplierHTTP(remote.Client().Transport.(*http.Transport)), base, test.provider, "test-key", []string{"model-a"})
			if fallback != test.fallback || (err != nil) != test.failed || !test.failed && !test.fallback && !slices.Equal(models, []string{"model-a"}) {
				t.Fatalf("models=%v fallback=%v err=%v", models, fallback, err)
			}
		})
	}
}

func TestSupplierSlotsShareRootAndDrain(t *testing.T) {
	now := time.Now()
	runtime := supplierRuntime{slots: map[string]map[string]supplierSlot{"account": {"root": {active: 2, until: now.Add(time.Minute)}}}}
	if !runtime.slotAvailableLocked("account", "root", 1, now) || runtime.slotAvailableLocked("account", "other", 1, now) {
		t.Fatal("root concurrency limit not applied")
	}
	runtime.dropIdleLocked("account")
	runtime.release("account", "root", true, nil)
	if runtime.active("account") != 1 {
		t.Fatal("drain cancelled an active request")
	}
	runtime.release("account", "root", true, nil)
	if runtime.active("account") != 0 || !runtime.slotAvailableLocked("account", "other", 1, now) {
		t.Fatal("drained slot was retained")
	}
}

func TestSupplierUsesAuthenticatedConnectWithoutSendingProviderKey(t *testing.T) {
	const account, host = "1234567890abcdef", "api.example.com"
	const secret = "supplier-control-key-is-at-least-32-bytes"
	var called atomic.Bool
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		if r.Method != http.MethodConnect || r.Host != host+":443" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Error("unexpected supplier CONNECT")
		}
		r.Header.Set("Authorization", r.Header.Get("Proxy-Authorization"))
		username, key, ok := r.BasicAuth()
		id, route, verified := egress.VerifySupplierTicket(secret, key, host, time.Now())
		if !ok || !verified || username != egress.SupplierProxyUser || id != account || route != "global" {
			t.Error("invalid authenticated CONNECT scope")
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer parent.Close()
	var server Server
	server.config.EgressControlURL, _ = url.Parse(parent.URL)
	server.config.EgressControlKey = secret
	transport, err := server.supplierTransport(account, host, egress.Resolution{Mode: "global"})
	if err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+"/v1/models", nil)
	request.Header.Set("Authorization", "Bearer provider-private-key")
	if _, err := supplierHTTP(transport).Do(request); err == nil || !called.Load() {
		t.Fatalf("CONNECT result: called=%v err=%v", called.Load(), err)
	}
}

func TestMixedConversationRootIsCallerScoped(t *testing.T) {
	parent := http.Header{"Thread-Id": {"root"}}
	child := http.Header{"Thread-Id": {"child"}, "X-Codex-Parent-Thread-Id": {"root"}}
	root := mixedConversation(parent, nil, "caller-key")
	if root == "" || root != mixedConversation(child, nil, "caller-key") || root == mixedConversation(parent, nil, "other-key") {
		t.Fatal("unexpected root scope")
	}
	payload := `{"prompt_cache_key":"root"}`
	body := &countingBody{replayBytes: int64(len(payload)), replay: func() io.Reader { return strings.NewReader(payload) }}
	if root != mixedConversation(nil, body, "caller-key") {
		t.Fatal("body affinity key lost")
	}
}

func TestMixedOfficialScopeUsesSingleAuthorizedAccount(t *testing.T) {
	const group, first, second = "e3c35297-dba1-4eef-bf43-e3f55fd385e4", "1234567890abcdef", "abcdef1234567890"
	const self = "00000000-0000-4000-8000-000000000002"
	layers := []gatewayproxy.AllocationGroup{{GroupID: self, AccountIDs: []string{first}, Tenant: true},
		{GroupID: group, AccountIDs: []string{first}}, {GroupID: gatewayproxy.PersonalLayerID, AllAccounts: true}}
	for _, test := range []struct {
		layer          int
		account, scope string
		tenant         bool
	}{{0, first, self, true}, {1, first, group, false}, {2, second, mixedDispatchScopeID, false}, {-1, second, mixedDispatchScopeID, false}} {
		pinned := mixedOfficialScope(layers, test.layer, test.account)
		if len(pinned) != 1 || pinned[0].AllAccounts || pinned[0].GroupID != test.scope || pinned[0].Tenant != test.tenant ||
			!slices.Equal(pinned[0].AccountIDs, []string{test.account}) {
			t.Fatalf("unexpected dispatch scope: %+v", pinned)
		}
	}
}

func TestLocalSupplierMatchesOnlyConfiguredBase(t *testing.T) {
	s := &Server{mux: http.NewServeMux()}
	s.config.PublicURL, _ = url.Parse("https://Gateway.Example:443/prefix/")
	for _, tc := range []struct {
		raw, version string
		local        bool
	}{
		{"https://GATEWAY.example:443/prefix/v1/", "v1", true},
		{"https://gateway.example/prefix", "v1beta", true},
		{"https://gateway.example/v1", "v1", false},
		{"https://gateway.example/prefix/extra", "v1", false},
		{"https://gateway.example.other.example/prefix", "v1", false},
	} {
		base, ok := egress.SupplierBaseURL(tc.raw, tc.version)
		if !ok {
			t.Fatal(tc.raw)
		}
		_, local := s.localSupplierClient("supplier", base, tc.version)
		if local != tc.local || local && base.Path != "/"+tc.version {
			t.Errorf("%s: local=%v path=%s", tc.raw, local, base.Path)
		}
	}
}

func TestLocalSupplierStreamsUntilClosed(t *testing.T) {
	type privateKey struct{}
	ctx := context.WithValue(t.Context(), privateKey{}, "outer")
	ctx = context.WithValue(ctx, supplierChainKey{}, []string{"A"})
	handlerDone := make(chan struct{})
	transport := localSupplierTransport{account: "B", handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		if r.Context().Value(privateKey{}) != nil || !slices.Equal(supplierChain(r.Context()), []string{"A", "B"}) {
			t.Error("unexpected internal context")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://gateway.example/v1/models", nil)
	resp, err := supplierHTTP(transport).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "first" {
		t.Fatalf("first frame %q: %v", buf, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handlerDone:
	default:
		t.Fatal("inner request survived closure")
	}
	if !slices.Equal(supplierChain(ctx), []string{"A"}) {
		t.Fatal("parent chain changed")
	}
}

func TestLocalSupplierAbortIsIncomplete(t *testing.T) {
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://gateway.example/v1/models", nil)
	client := supplierHTTP(localSupplierTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic(http.ErrAbortHandler)
	})})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if string(body) != "partial" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("body %q: %v", body, err)
	}
}
