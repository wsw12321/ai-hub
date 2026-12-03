package gatewayplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type slowAccountListHost struct {
	Host
	calls atomic.Int32
}

func (h *slowAccountListHost) AuthList() ([]AuthEntry, error) {
	h.calls.Add(1)
	time.Sleep(200 * time.Millisecond) // Synthetic latency, not a production measurement.
	return h.Host.AuthList()
}

func TestConcurrentAccountListingsShareRefresh(t *testing.T) {
	for _, batch := range []int{8, 32} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, 1)
				entries, err := f.host.AuthList()
				if err != nil {
					t.Fatal(err)
				}
				data, _ := json.Marshal(map[string]any{"files": entries})
				var statusCalls atomic.Int32
				statusStarted := make(chan struct{}, batch)
				releaseStatus := make(chan struct{})
				f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) {
					statusCalls.Add(1)
					statusStarted <- struct{}{}
					<-releaseStatus
					return http.StatusOK, data, nil
				}
				slow := &slowAccountListHost{Host: f.host}
				f.plugin.inventory.host = slow
				done := make(chan []byte, batch)
				start := time.Now()
				// Half join during inventory I/O, the rest during native status I/O.
				for i := 0; i < batch/2; i++ {
					go func() { done <- f.plugin.listAccounts(ProviderCodex) }()
				}
				<-statusStarted
				for i := batch / 2; i < batch; i++ {
					go func() { done <- f.plugin.listAccounts(ProviderCodex) }()
				}
				synctest.Wait()
				close(releaseStatus)
				for i := 0; i < batch; i++ {
					raw := <-done
					var response pluginapi.ManagementResponse
					var env envelope
					if json.Unmarshal(raw, &env) != nil || !env.OK || json.Unmarshal(env.Result, &response) != nil || response.StatusCode != 200 || !bytes.Contains(response.Body, []byte(`"available"`)) {
						t.Fatalf("invalid response: %s", raw)
					}
				}
				if slow.calls.Load() != 1 || statusCalls.Load() != 1 || time.Since(start) != 200*time.Millisecond {
					t.Fatalf("inventory=%d native=%d duration=%v", slow.calls.Load(), statusCalls.Load(), time.Since(start))
				}
				// The following read must recheck native status rather than cache success.
				entries[0].Status = "error"
				data, _ = json.Marshal(map[string]any{"files": entries})
				accounts, code := f.plugin.readAccountList(ProviderCodex)
				if code != "" || len(accounts) != 1 || accounts[0].Status != "error" || slow.calls.Load() != 2 || statusCalls.Load() != 2 {
					t.Fatalf("stale next read: %+v code=%s", accounts, code)
				}
			})
		})
	}
}

func TestAccountListSharesFailureWithoutCachingIt(t *testing.T) {
	for _, stage := range []string{"inventory", "status"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, 1)
				slow := &slowAccountListHost{Host: f.host}
				f.plugin.inventory.host = slow
				f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) {
					return 503, nil, errors.New("synthetic status failure")
				}
				if stage == "inventory" {
					f.host.listErr = errors.New("synthetic inventory failure")
				}
				done := make(chan string, 8)
				for i := 0; i < 8; i++ {
					go func() { _, code := f.plugin.readAccountList(ProviderCodex); done <- code }()
				}
				want := "account_status_unavailable"
				if stage == "inventory" {
					want = "account_registry_unavailable"
				}
				for i := 0; i < 8; i++ {
					if code := <-done; code != want {
						t.Fatalf("code=%s", code)
					}
				}
				if slow.calls.Load() != 1 {
					t.Fatalf("inventory calls=%d", slow.calls.Load())
				}
				f.host.listErr = nil
				entries, _ := f.host.AuthList()
				data, _ := json.Marshal(map[string]any{"files": entries})
				f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) { return 200, data, nil }
				if accounts, code := f.plugin.readAccountList(ProviderCodex); code != "" || len(accounts) != 1 || slow.calls.Load() != 2 {
					t.Fatalf("failure cached: code=%s accounts=%v", code, accounts)
				}
			})
		})
	}
}

func TestAccountListCopiesAndProviderIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, 1)
		entries, _ := f.host.AuthList()
		data, _ := json.Marshal(map[string]any{"files": entries})
		release := make(chan struct{})
		f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) {
			<-release
			return 200, data, nil
		}
		done := make(chan []Account, 2)
		for i := 0; i < 2; i++ {
			go func() { accounts, _ := f.plugin.readAccountList(ProviderCodex); done <- accounts }()
		}
		synctest.Wait()
		// A different provider must not get the in-flight Codex response.
		accounts, code := f.plugin.readAccountList(ProviderClaude)
		if code != "" || len(accounts) != 0 {
			t.Fatalf("provider crossed: %s %+v", code, accounts)
		}
		close(release)
		first, second := <-done, <-done
		if len(first) != 1 || len(second) != 1 {
			t.Fatal("missing accounts")
		}
		first[0].Status = "changed"
		if second[0].Status == "changed" {
			t.Fatal("response copies share mutable accounts")
		}
	})
}

func TestAccountStatusMutationDoesNotJoinOlderListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, 1)
		entries, _ := f.host.AuthList()
		oldEntries := append([]AuthEntry(nil), entries...)
		oldEntries[0].Status = "error"
		oldData, _ := json.Marshal(map[string]any{"files": oldEntries})
		newData, _ := json.Marshal(map[string]any{"files": entries})
		release := make(chan struct{})
		var calls atomic.Int32
		f.plugin.cpaManagement = func(context.Context, string, string, url.Values, []byte) (int, []byte, error) {
			if calls.Add(1) == 1 {
				<-release
				return 200, oldData, nil
			}
			return 200, newData, nil
		}
		done := make(chan []Account, 1)
		go func() { accounts, _ := f.plugin.readAccountList(ProviderCodex); done <- accounts }()
		synctest.Wait()
		status, fields, body := f.manage(http.MethodPut, managementPrefix+"upstream-accounts/status", url.Values{"id": {f.ids["a"]}}, `{"enabled":true}`)
		if status != 200 || string(fields["status"]) != `"available"` || calls.Load() != 2 || len(f.host.resets) != 1 {
			t.Fatalf("mutation joined old query: status=%d body=%s native calls=%d", status, body, calls.Load())
		}
		close(release)
		if old := <-done; old[0].Status != "error" {
			t.Fatalf("old query=%+v", old)
		}
		current, code := f.plugin.readAccountList(ProviderCodex)
		if code != "" || current[0].Status != "active" || calls.Load() != 3 {
			t.Fatalf("old result retained: %s %+v", code, current)
		}
	})
}
