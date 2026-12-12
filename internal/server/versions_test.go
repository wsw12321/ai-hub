package server

import (
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

func versionTestRequest(t *testing.T, s *Server, body string, anonymous bool, origin string) *httptest.ResponseRecorder {
	t.Helper()
	method, path := "GET", "/admin/versions"
	if body != "" {
		method, path = "POST", path+"/jobs"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	r.Header.Set("Authorization", "Bearer browser-secret")
	if !anonymous {
		addBillingSourceTestSession(t, r)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestVersionRoutesAuthorization(t *testing.T) {
	now := time.Now()
	origin := "https://gateway.example"
	for _, tc := range []struct {
		role, origin string
		verified     *time.Time
		anonymous    bool
		get, post    int
	}{
		{store.UserRoleOwner, origin, &now, true, 401, 401},
		{store.UserRoleMember, origin, &now, false, 403, 403},
		{store.UserRoleOwner, origin, nil, false, 503, 403},
		{store.UserRoleOwner, "https://foreign.example", &now, false, 503, 403},
		{store.UserRoleOwner, origin, &now, false, 503, 503},
	} {
		s, _ := newBillingSourceTestServer(t, tc.role, tc.verified)
		s.versionClient = newVersionClient(filepath.Join(t.TempDir(), "missing.sock"))
		for body, want := range map[string]int{"": tc.get, `{"action":"fetch"}`: tc.post} {
			w := versionTestRequest(t, s, body, tc.anonymous, tc.origin)
			if w.Code != want || (want == 503 && !strings.Contains(w.Body.String(), "version_service_unavailable")) {
				t.Errorf("role %s request %s: got %d want %d body=%s", tc.role, body, w.Code, want, w.Body.String())
			}
		}
	}
}

func TestVersionJobStrictInput(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, &now)
	for _, body := range []string{
		`{}`, `{"action":"exec","command":"id"}`, `{"action":"exec"}`,
		`{"action":"backup","actor":"fake"}`, `{"action":"fetch","revision":""}`,
		`{"action":"fetch","service":null}`, `{"Action":"fetch"}`, `{"action":"fetch"}{}`,
		`{"action":"fetch","action":"backup"}`, `{"action":"restart","service":"postgres"}`,
		`{"action":"restart"}`, `{"action":"restart","service":"--all"}`,
		`{"action":"drill","backup":"../gateway-20261212T110000Z.dump.age"}`,
		`{"action":"drill","backup":"gateway-20261212T110000Z.dump.age.sha256"}`,
		`{"action":"select","revision":"main"}`, `{"action":"upgrade","revision":"HEAD"}`,
		`{"action":"rollback"}`, `{"action":"pull","revision":"ffffffffffffffffffffffffffffffffffffffff","service":"gateway"}`,
	} {
		if w := versionTestRequest(t, s, body, false, "https://gateway.example"); w.Code != 400 {
			t.Errorf("request %s: got %d body=%s", body, w.Code, w.Body.String())
		}
	}
	w := versionTestRequest(t, s, `{"action":"fetch"}`+strings.Repeat(" ", 1024), false, "https://gateway.example")
	if w.Code != 413 {
		t.Fatalf("oversized request: %d", w.Code)
	}
}

func versionTestClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	manager := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	t.Cleanup(func() { _ = manager.Close() })
	go func() { _ = manager.Serve(ln) }()
	return newVersionClient(socket)
}

func TestVersionManagerSocketProtocol(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, &now)
	const origin = "https://gateway.example"
	s.versionClient = versionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.RequestURI != "/state" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("unsafe state request %s %s", r.Method, r.RequestURI)
		}
		w.Header().Set("Set-Cookie", "secret")
		_, _ = io.WriteString(w, `{"current":"a","commits":[{"subject":"token=secret"}],"backups":[],"services":[],"jobs":[{"id":"1","action":"fetch","actor":"self-1","status":"succeeded","logs":["Bearer secret"]}],"debug":"secret"}`)
	})
	w := versionTestRequest(t, s, "", false, origin)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), `"current":"a"`) {
		t.Fatalf("unsafe state reply: %d %s", w.Code, w.Body.String())
	}
	rev := strings.Repeat("a", 40)
	for _, command := range []map[string]string{
		{"action": "fetch"}, {"action": "backup"}, {"action": "drill", "backup": "gateway-20261212T110000Z.dump.age"},
		{"action": "select", "revision": rev}, {"action": "pull", "revision": rev},
		{"action": "upgrade", "revision": rev}, {"action": "upgrade", "revision": rev, "service": "gateway"},
		{"action": "rollback", "revision": rev}, {"action": "restart", "service": "codex-compat"},
		{"action": "restart", "service": "account-egress"},
	} {
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		command["actor"] = "self-1"
		s.versionClient = versionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.RequestURI != "/jobs" || r.ContentLength <= 0 || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Errorf("unsafe job request %s %s", r.Method, r.RequestURI)
			}
			var got map[string]string
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !maps.Equal(command, got) {
				t.Errorf("got %v want %v, error %v", got, command, err)
			}
			writeJSON(w, 202, map[string]any{"id": "job", "action": got["action"], "actor": got["actor"], "status": "running", "stderr": "secret", "logs": []string{"password=secret"}})
		})
		w := versionTestRequest(t, s, string(raw), false, origin)
		if w.Code != 202 || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), `"id":"job"`) {
			t.Errorf("job %v: %d %s", command, w.Code, w.Body.String())
		}
	}
}

func TestVersionManagerRejectsBadReplies(t *testing.T) {
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, &now)
	for _, reply := range []string{
		"null", "{}", `{"services":[],"backups":[],"commits":[],"jobs":[{}]}`,
	} {
		s.versionClient = versionTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, reply)
		})
		if w := versionTestRequest(t, s, "", false, "https://gateway.example"); w.Code != 503 {
			t.Errorf("accepted malformed state %q: %d", reply, w.Code)
		}
	}
	for _, tc := range []struct {
		code  int
		reply string
		want  int
	}{
		{400, "secret", 400}, {409, "secret", 409}, {500, "secret", 503}, {307, "secret", 503},
		{202, `{"action":"fetch","id":"1","actor":"wrong","status":"running","logs":[]}`, 503},
		{202, `{}`, 503}, {202, `not JSON`, 503},
		{202, `{"action":"fetch","id":"1","actor":"self-1","status":"running","logs":[]}` + strings.Repeat(" ", 2<<20), 503},
	} {
		s.versionClient = versionTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.RequestURI != "/jobs" {
				t.Errorf("followed redirect to %s", r.RequestURI)
			}
			w.Header().Set("Location", "/private")
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.reply)
		})
		w := versionTestRequest(t, s, `{"action":"fetch"}`, false, "https://gateway.example")
		if w.Code != tc.want || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("host %d: got %d %s", tc.code, w.Code, w.Body.String())
		}
	}
}
