package gatewayplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestManagementListsCurrentCPAStatus(t *testing.T) {
	f := newFixture(t, 6)
	// The callback retains the error after a transient failure's cooldown.
	for i := range f.host.entries {
		f.host.entries[i].Status = "error"
		f.host.entries[i].Unavailable = true
	}
	if err := f.plugin.control.SetEnabled(f.ids["d"], false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.plugin.control.MarkQuotaExhausted(f.ids["e"], f.plugin.control.Version(f.ids["e"])); err != nil {
		t.Fatal(err)
	}
	entries, _ := f.host.AuthList()
	for i := range entries {
		entries[i].Status, entries[i].Unavailable = "active", false
	}
	entries[1].Status, entries[1].Unavailable = "error", true // still cooling or an authentication failure
	entries[2].Disabled = true
	entries[5].Unavailable = true
	// An old duplicate must not supply the selected credential's status.
	f.host.addCodex("a-old", "acct-a", f.clock.Add(-1))
	entries = append(entries, AuthEntry{ID: "a-old", AuthIndex: "idx-a-old", Provider: ProviderCodex, Status: "error", Unavailable: true})
	calls := 0
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/v0/management/auth-files" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+testManagementKey {
			t.Errorf("unexpected status request: %s %s", r.Method, r.URL)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": entries})
	}))
	defer cpa.Close()
	f.plugin.cfg.LoopbackURL = cpa.URL

	for _, recovered := range []bool{false, true} {
		status, fields, body := f.manage(http.MethodGet, managementPrefix+"upstream-accounts", nil, "")
		var rows []accountView
		if status != http.StatusOK || json.Unmarshal(fields["accounts"], &rows) != nil || len(rows) != 6 {
			t.Fatalf("listing: %d %s", status, body)
		}
		wantHost := map[string]string{"a": "active", "b": "error", "c": "disabled", "d": "active", "e": "active", "f": "unavailable"}
		if recovered {
			wantHost["b"] = "active"
		}
		for name, want := range wantHost {
			for _, row := range rows {
				if row.ID != f.ids[name] {
					continue
				}
				wantFinal := "unavailable"
				if name == "a" || name == "b" && recovered {
					wantFinal = "available"
				}
				if row.CliproxyStatus != want || row.Status != wantFinal {
					t.Errorf("account %s: %+v, want %s/%s", name, row, want, wantFinal)
				}
			}
		}
		// Recovery must be visible on the next read without a successful
		// request or any change to the callback's historical error.
		entries[1].Status, entries[1].Unavailable = "active", false
	}
	if calls != 2 {
		t.Fatalf("%d native reads, want one per listing", calls)
	}
	account, found, err := f.plugin.inventory.Find(ProviderCodex, f.ids["a"])
	if err != nil || !found || account.Status != "error" || !account.Unavailable || len(f.host.resets) != 0 {
		t.Fatalf("display read changed routing state: %+v, %v, resets %v", account, err, f.host.resets)
	}
}

func TestManagementStatusReadFailureDoesNotUseHistoricalState(t *testing.T) {
	valid := `{"id":"a","auth_index":"idx-a","provider":"codex","status":"active","disabled":false,"unavailable":false}`
	for name, response := range map[string]struct {
		status int
		body   string
		err    error
	}{
		"transport":       {0, "", context.DeadlineExceeded},
		"http error":      {http.StatusBadGateway, `{"error":"secret"}`, nil},
		"malformed":       {http.StatusOK, `{"files":`, nil},
		"missing account": {http.StatusOK, `{"files":[]}`, nil},
		"missing status":  {http.StatusOK, `{"files":[` + strings.Replace(valid, `"active"`, `""`, 1) + `]}`, nil},
		"wrong index":     {http.StatusOK, `{"files":[` + strings.Replace(valid, `idx-a`, `idx-other`, 1) + `]}`, nil},
		"wrong id":        {http.StatusOK, `{"files":[` + strings.Replace(valid, `"id":"a"`, `"id":"other"`, 1) + `]}`, nil},
		"wrong provider":  {http.StatusOK, `{"files":[` + strings.Replace(valid, `codex`, `claude`, 1) + `]}`, nil},
		"duplicate index": {http.StatusOK, `{"files":[` + valid + `,` + valid + `]}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1)
			f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) {
				return response.status, []byte(response.body), response.err
			}
			status, fields, body := f.manage(http.MethodGet, managementPrefix+"upstream-accounts", nil, "")
			if status != http.StatusServiceUnavailable || string(fields["error"]) != `"account_status_unavailable"` || len(fields) != 1 {
				t.Fatalf("status read failure: %d %s", status, body)
			}
		})
	}
}

func TestManagementSetStatusUsesCurrentCPAStatus(t *testing.T) {
	f := newFixture(t, 1)
	f.host.entries[0].Status, f.host.entries[0].Unavailable = "error", true
	entry := f.host.entries[0]
	entry.Status, entry.Unavailable = "active", false
	f.plugin.cpaManagement = func(_ context.Context, method, path string, query url.Values, _ []byte) (int, []byte, error) {
		if method != http.MethodGet || path != "/v0/management/auth-files" || query.Get("auth_index") != "idx-a" {
			t.Errorf("unexpected status request: %s %s %v", method, path, query)
		}
		if len(f.host.resets) != 1 {
			t.Error("status read preceded the cooldown reset")
		}
		data, _ := json.Marshal(map[string]any{"files": []AuthEntry{entry}})
		return http.StatusOK, data, nil
	}
	status, fields, body := f.manage(http.MethodPut, managementPrefix+"upstream-accounts/status", url.Values{"id": {f.ids["a"]}}, `{"enabled":true}`)
	if status != http.StatusOK || string(fields["cliproxy_status"]) != `"active"` || string(fields["status"]) != `"available"` {
		t.Fatalf("enable response: %d %s", status, body)
	}
}
