package gatewayplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func stubStatusEntries(f *fixture, list func() []cpaStatusEntry) {
	f.plugin.cpaManagement = func(_ context.Context, method, path string, query url.Values, _ []byte) (int, []byte, error) {
		if method != http.MethodGet || path != "/v0/management/auth-files" || len(query) != 0 {
			f.t.Fatalf("unexpected status read: %s %s %v", method, path, query)
		}
		data, _ := json.Marshal(map[string]any{"files": list()})
		return http.StatusOK, data, nil
	}
}

func TestAccountErrorIdentityMatchesCurrentCredential(t *testing.T) {
	const path = managementPrefix + "upstream-accounts/error-identity"
	for _, test := range []struct {
		name         string
		useCreatedAt bool
	}{
		{"a", false},
		{"codex-import-0123456789abcdef01234567.json", true},
		{"codex-import-0123456789abcdef0123456X.json", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, 1)
			f.host.entries[0].Name = test.name
			entry := cpaStatusEntry{AuthEntry: f.host.entries[0], StatusMessage: "token expired"}
			entry.CreatedAt = f.clock.Add(-24 * time.Hour)
			entry.ModTime = f.clock.Add(-time.Hour)
			entry.Status = "error"
			stubStatusEntries(f, func() []cpaStatusEntry { return []cpaStatusEntry{entry} })
			query := url.Values{"id": {f.ids["a"]}}
			status, _, body := f.manage(http.MethodGet, path, query, "")
			var result accountLogIdentity
			wantSince := entry.ModTime
			if test.useCreatedAt {
				wantSince = entry.CreatedAt
			}
			if status != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil ||
				result.AccountID != f.ids["a"] || result.Provider != "codex" || result.AuthFile != test.name ||
				!result.ValidSince.Equal(wantSince) || result.CurrentError != "token expired" {
				t.Fatalf("error identity: %d %s", status, body)
			}
			entry.Status = "active"
			if status, _, body := f.manage(http.MethodGet, path, query, ""); status != http.StatusOK || strings.Contains(body, "current_error") {
				t.Fatalf("recovered: %d %s", status, body)
			}
		})
	}
}

func TestAccountErrorIdentityFailsClosed(t *testing.T) {
	for name, change := range map[string]func(*fixture, *cpaStatusEntry) []cpaStatusEntry{
		"unknown file": func(_ *fixture, _ *cpaStatusEntry) []cpaStatusEntry { return nil },
		"ambiguous basename": func(_ *fixture, entry *cpaStatusEntry) []cpaStatusEntry {
			other := *entry
			other.ID, other.Name = "unregistered", "subdir/"+entry.Name
			return []cpaStatusEntry{*entry, other}
		},
		"changed physical identity": func(f *fixture, entry *cpaStatusEntry) []cpaStatusEntry {
			f.host.docs[entry.AuthIndex] = `{"type":"codex","account_id":"replacement"}`
			return []cpaStatusEntry{*entry}
		},
		"api key mask": func(_ *fixture, entry *cpaStatusEntry) []cpaStatusEntry {
			entry.AccountType = "api_key"
			return []cpaStatusEntry{*entry}
		},
		"unknown lifetime": func(_ *fixture, entry *cpaStatusEntry) []cpaStatusEntry {
			entry.ModTime = time.Time{}
			return []cpaStatusEntry{*entry}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1)
			entry := cpaStatusEntry{AuthEntry: f.host.entries[0], StatusMessage: "private"}
			stubStatusEntries(f, func() []cpaStatusEntry { return change(f, &entry) })
			status, fields, body := f.manage(http.MethodGet, managementPrefix+"upstream-accounts/error-identity", url.Values{"id": {f.ids["a"]}}, "")
			if status != http.StatusServiceUnavailable || string(fields["error"]) != `"account_error_identity_unavailable"` || len(fields) != 1 {
				t.Fatalf("unsafe identity: %d %s", status, body)
			}
		})
	}
}
