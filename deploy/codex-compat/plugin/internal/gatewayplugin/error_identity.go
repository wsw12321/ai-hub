package gatewayplugin

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// accountErrorIdentity is a management-key-only response. The Gateway uses
// the basename internally to match CPA log records and sanitizes current_error
// the same way it sanitizes an error from those logs before displaying it.
type accountLogIdentity struct {
	AccountID    string    `json:"account_id"`
	Provider     string    `json:"provider"`
	AuthFile     string    `json:"auth_file"`
	ValidSince   time.Time `json:"valid_since"`
	CurrentError string    `json:"current_error,omitempty"`
}

func (p *Plugin) accountErrorIdentity(provider string, query url.Values) []byte {
	id, ok := quotaAccountID(query)
	if !ok {
		return managementError(http.StatusBadRequest, "invalid_request")
	}
	accounts, err := p.inventory.All()
	if err != nil {
		return managementError(http.StatusServiceUnavailable, "account_registry_unavailable")
	}
	var selected *Account
	for i := range accounts {
		if accounts[i].Provider == provider && accounts[i].ID == id {
			if selected != nil {
				return managementError(http.StatusServiceUnavailable, "account_error_identity_unavailable")
			}
			selected = &accounts[i]
		}
	}
	if selected == nil {
		return managementError(http.StatusNotFound, "upstream_account_not_found")
	}
	// Include unregistered credentials in the collision check. The log writer
	// uses filepath.Base, so two different host paths can become identical.
	entries, err := p.cpaStatusEntries(nil)
	if err != nil {
		return managementError(http.StatusServiceUnavailable, "account_error_identity_unavailable")
	}
	match, ok := uniqueLogCredential(*selected, entries)
	if !ok {
		return managementError(http.StatusServiceUnavailable, "account_error_identity_unavailable")
	}
	// Verify the physical credential again instead of trusting the inventory's
	// cached interpretation of a potentially replaced file.
	raw, err := p.host.AuthJSON(match.AuthIndex)
	if err != nil || p.inventory.identify(provider, match.Name, raw).id != id {
		return managementError(http.StatusServiceUnavailable, "account_error_identity_unavailable")
	}
	since := match.ModTime
	if isGeneratedImport(provider, match.Name) && !match.CreatedAt.IsZero() {
		// Imports generate a fresh 96-bit random basename for every
		// registration. The supported import path cannot reuse it. Refreshing
		// that credential updates mtime but preserves its identity.
		since = match.CreatedAt
	}
	if since.IsZero() || since.After(p.now()) {
		return managementError(http.StatusServiceUnavailable, "account_error_identity_unavailable")
	}
	result := accountLogIdentity{AccountID: id, Provider: provider, AuthFile: match.Name, ValidSince: since.UTC()}
	if !match.Disabled && (match.Status == "error" || match.Unavailable) {
		// Drop oversized messages whole. A partial credential value at a
		// truncation boundary could defeat the Gateway's final redaction.
		if len(match.StatusMessage) <= 4096 {
			result.CurrentError = strings.Join(strings.Fields(match.StatusMessage), " ")
		}
	}
	return managementJSON(http.StatusOK, result)
}

func uniqueLogCredential(account Account, entries []cpaStatusEntry) (cpaStatusEntry, bool) {
	name := account.Name
	if name == "" || len(name) > 255 || name == "." || name == ".." || filepath.Base(name) != name ||
		strings.ContainsAny(name, "\\=") || strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return cpaStatusEntry{}, false
	}
	var match cpaStatusEntry
	for _, entry := range entries {
		if entry.Provider != account.Provider || filepath.Base(entry.Name) != name {
			continue
		}
		if match.AuthIndex != "" || entry.AuthIndex != account.AuthIndex || entry.ID != account.AuthID ||
			entry.Name != name || entry.Source != "file" || entry.RuntimeOnly || entry.AccountType == "api_key" || entry.Status == "" {
			return cpaStatusEntry{}, false
		}
		match = entry
	}
	return match, match.AuthIndex != ""
}

func isGeneratedImport(provider, name string) bool {
	if provider != ProviderCodex && provider != ProviderClaude {
		return false
	}
	prefix := provider + "-import-"
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	random, ok := strings.CutSuffix(suffix, ".json")
	if !ok || len(random) != 24 || random != strings.ToLower(random) {
		return false
	}
	_, err := hex.DecodeString(random)
	return err == nil
}
