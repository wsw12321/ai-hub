package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/wsw/codex-gateway/internal/cpalogs"
	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/store"
)

type accountCPAErrorsResponse struct {
	AccountID    string          `json:"account_id"`
	Entries      []cpalogs.Entry `json:"entries"`
	CurrentError string          `json:"current_error,omitempty"`
}

func (s *Server) accountCPAErrors(w http.ResponseWriter, r *http.Request) {
	id, tenant := r.PathValue("id"), requestTenant(r)
	if !validUpstreamAccountID(id) {
		cpaErrorsAccountNotFound(w, r)
		return
	}
	user := userFrom(r.Context())
	if !(user.Role == store.UserRoleOwner && tenant == "" || user.Role == store.UserRoleMember && tenant != "" && tenant == user.ID) {
		httpx.WriteError(w, r, http.StatusForbidden, "permission_error", "forbidden", "没有查看此账号报错的权限")
		return
	}
	if s.store == nil || s.readCPAErrorLogs == nil {
		cpaErrorsUnavailable(w, r)
		return
	}

	// Keep the same audit retention horizon across both ownership reads.
	asOf := time.Now().UTC()
	provider, ownerSince, ok := s.cpaErrorScope(w, r, id, tenant, asOf)
	if !ok {
		return
	}
	client := s.providerAccountClient(provider)
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	identity, err := client.AccountErrorIdentity(ctx, id)
	if err != nil {
		cpaErrorsUnavailable(w, r)
		return
	}
	since := identity.ValidSince
	if tenant != "" && ownerSince.After(since) {
		since = ownerSince
	}
	entries, err := s.readCPAErrorLogs(ctx, "/run/cpa-logs", identity.Provider, identity.AuthFile, since)
	if err != nil {
		cpaErrorsUnavailable(w, r)
		return
	}
	// A credential file can be replaced or reassigned while Docker's logs
	// are being read. Discard the result if either identity or grant changed.
	current, err := client.AccountErrorIdentity(ctx, id)
	if err != nil || current.AuthFile != identity.AuthFile || !current.ValidSince.Equal(identity.ValidSince) {
		cpaErrorsUnavailable(w, r)
		return
	}
	nowProvider, nowOwnerSince, ok := s.cpaErrorScope(w, r, id, tenant, asOf)
	if !ok {
		return
	}
	if nowProvider != provider || !nowOwnerSince.Equal(ownerSince) {
		cpaErrorsAccountNotFound(w, r)
		return
	}
	if entries == nil {
		entries = []cpalogs.Entry{}
	}
	response := accountCPAErrorsResponse{AccountID: id, Entries: entries}
	if current.CurrentError != "" {
		reason := cpalogs.SafeReason(current.CurrentError)
		// CPA dates credential updates, but does not date the current error.
		// A tenant sees its text only if their scoped history corroborates it.
		if tenant == "" || slices.ContainsFunc(entries, func(e cpalogs.Entry) bool { return e.Reason == reason }) {
			response.CurrentError = reason
		} else {
			response.CurrentError = "CPA 当前报告账号异常，当前归属期间的日志尚无可核实的具体原因。"
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) cpaErrorScope(w http.ResponseWriter, r *http.Request, id, tenant string, asOf time.Time) (string, time.Time, bool) {
	provider, since, err := s.store.AccountCPAErrorScope(r.Context(), id, tenant, asOf)
	if errors.Is(err, store.ErrNotFound) || err == nil && !cpaProvider(provider) {
		cpaErrorsAccountNotFound(w, r)
		return "", time.Time{}, false
	}
	if err != nil {
		internalError(s, w, r, "read CPA history ownership", err)
		return "", time.Time{}, false
	}
	return provider, since, true
}

func cpaErrorsAccountNotFound(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, http.StatusNotFound, "invalid_request_error", "upstream_account_not_found", "上游账号不存在")
}

func cpaErrorsUnavailable(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, http.StatusServiceUnavailable, "upstream_error", "cpa_errors_unavailable", "暂时无法读取该账号的 CPA 报错记录")
}
