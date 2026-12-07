//go:build integration

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/cpalogs"
	gatewayproxy "github.com/wsw/codex-gateway/internal/proxy"
	"github.com/wsw/codex-gateway/internal/store"
)

func TestAccountCPAErrorsHTTPPostgresIntegration(t *testing.T) {
	f := newInvitationHTTPFixture(t)
	ctx := context.Background()
	alice, _, aliceCookie := profileHTTPMember(t, f, "logs-alice")
	bob, _, bobCookie := profileHTTPMember(t, f, "logs-bob")
	f.s.config.EgressControlKey = strings.Repeat("k", 32)
	db := f.s.store.DB()
	if _, err := db.ExecContext(ctx, "UPDATE marketplace_settings SET enabled=true"); err != nil {
		t.Fatal(err)
	}
	const account, supplier, platform = "a111111111111111", "b111111111111111", "c111111111111111"
	created := time.Now().Add(-7 * 24 * time.Hour).UTC().Truncate(time.Microsecond)
	credentialSince := created.Add(-time.Hour)
	if _, err := db.ExecContext(ctx, `INSERT INTO upstream_accounts(id,provider,owner_user_id,credential_kind,created_at,updated_at)
		VALUES ($1,'anthropic',$4,'oauth',$5,$5),($2,'anthropic',$4,'supplier',$5,$5),($3,'codex',NULL,'oauth',$5,$5)`, account, supplier, platform, alice.ID, created); err != nil {
		t.Fatal(err)
	}

	var lookups atomic.Int32
	var replaced atomic.Bool
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pluginRoutePrefix+"anthropic-accounts/error-identity" || r.URL.Query().Get("id") != account ||
			r.Header.Get("Authorization") != "Bearer "+testManagementKey {
			t.Errorf("unexpected plugin call %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		lookups.Add(1)
		file := "private-credential.json"
		if replaced.Load() {
			file = "replacement.json"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gatewayproxy.AccountErrorIdentity{
			AccountID: account, Provider: "claude", AuthFile: file,
			ValidSince: credentialSince, CurrentError: "upstream timeout (private diagnostic)",
		})
	}))
	t.Cleanup(sidecar.Close)
	base, _ := url.Parse(sidecar.URL)
	f.s.anthropic = withManagement(gatewayproxy.NewCPAAnthropic(base, "unused"))
	member := "/admin/me/providers/"
	admin := "/admin/upstream-accounts/"
	get := func(path, cookie string, status int) *httptest.ResponseRecorder {
		return f.send(t, http.MethodGet, path+"/cpa-errors", nil, cookie, status)
	}
	get(member+account, bobCookie, 404)
	get(member+supplier, aliceCookie, 404)
	get(member+platform, aliceCookie, 404)
	get(admin+supplier, f.cookie, 404)
	get(admin+account, aliceCookie, 403)
	if lookups.Load() != 0 {
		t.Fatal("an unauthorized reader reached CPA")
	}

	var wantSince time.Time
	authorizedEntries := []cpalogs.Entry{{Time: time.Now().UTC(), Reason: "upstream timeout"}}
	read := func(_ context.Context, _ string, provider, authFile string, since time.Time) ([]cpalogs.Entry, error) {
		if provider != "claude" || authFile != "private-credential.json" || !since.Equal(wantSince) {
			t.Fatalf("reader received wrong credential or time boundary: %q %q %s, want since %s", provider, authFile, since, wantSince)
		}
		return authorizedEntries, nil
	}
	f.s.readCPAErrorLogs = read
	wantSince = credentialSince
	get(admin+account, f.cookie, 200)
	wantSince = created
	w := get(member+account, aliceCookie, 200)
	if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("response exposed private file/diagnostic or could be cached: %v %s", w.Header(), w.Body)
	}
	decoded := invitationResponse(t, w)
	if decoded["current_error"] != "upstream timeout" || len(decoded["entries"].([]any)) != 1 {
		t.Fatalf("unexpected response: %v", decoded)
	}

	// Changing the filename-to-account mapping mid-read invalidates the scan.
	f.s.readCPAErrorLogs = func(ctx context.Context, dir, provider, file string, since time.Time) ([]cpalogs.Entry, error) {
		replaced.Store(true)
		return read(ctx, dir, provider, file, since)
	}
	get(member+account, aliceCookie, 503)
	replaced.Store(false)

	transfer := func(from, to string) {
		t.Helper()
		_, err := f.s.store.WithUpstreamProvider(store.UpstreamProviderAnthropic).TransferUpstreamAccountOwner(ctx, store.TransferUpstreamAccountParams{
			AccountID: account, NewOwnerUserID: to, ExpectedOwnerUserID: from, Actor: store.EgressActor{UserID: f.owner.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A transfer during the read must discard even a fully assembled result.
	f.s.readCPAErrorLogs = func(ctx context.Context, dir, provider, file string, since time.Time) ([]cpalogs.Entry, error) {
		transfer(alice.ID, bob.ID)
		return read(ctx, dir, provider, file, since)
	}
	get(member+account, aliceCookie, 404)
	get(member+account, aliceCookie, 404)
	if err := db.QueryRowContext(ctx, `SELECT max(occurred_at) FROM audit_events
		WHERE subject_id=$1 AND event_type='upstream_account.owner_changed'`, account).Scan(&wantSince); err != nil {
		t.Fatal(err)
	}
	authorizedEntries = nil
	f.s.readCPAErrorLogs = read
	w = get(member+account, bobCookie, 200)
	decoded = invitationResponse(t, w)
	if decoded["current_error"] != "CPA 当前报告账号异常，当前归属期间的日志尚无可核实的具体原因。" ||
		len(decoded["entries"].([]any)) != 0 || strings.Contains(w.Body.String(), "upstream timeout") {
		t.Fatalf("new owner should see only the present abnormal status: %v", decoded)
	}
	f.s.readCPAErrorLogs = func(context.Context, string, string, string, time.Time) ([]cpalogs.Entry, error) {
		return nil, errors.New("fixture unavailable")
	}
	get(member+account, bobCookie, 503)
	if _, err := db.ExecContext(ctx, `UPDATE upstream_accounts SET credential_removed_at=now() WHERE id=$1`, account); err != nil {
		t.Fatal(err)
	}
	get(member+account, bobCookie, 404)
	get(admin+account, f.cookie, 404)
}
