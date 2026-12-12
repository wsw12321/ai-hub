package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"

	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/security"
)

// Only the host-side manager has deployment credentials. This client never
// consults HTTP proxy settings, forwards browser headers, or follows redirects.
func newVersionClient(socket string) *http.Client {
	return &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxConnsPerHost:        4,
			MaxResponseHeaderBytes: 16 << 10,
		},
	}
}

type versionCommand struct {
	Action   string  `json:"action"`
	Actor    string  `json:"actor"`
	Revision *string `json:"revision,omitempty"`
	Service  *string `json:"service,omitempty"`
	Backup   *string `json:"backup,omitempty"`
}

var (
	versionRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)
	versionBackup   = regexp.MustCompile(`^gateway-[0-9]{8}T[0-9]{6}Z\.dump\.age$`)
)

func (c versionCommand) valid() bool {
	if c.Revision != nil && !versionRevision.MatchString(*c.Revision) {
		return false
	}
	if c.Service != nil {
		switch *c.Service {
		case "gateway", "codex-compat", "account-egress":
		default:
			return false
		}
	}
	switch c.Action {
	case "fetch", "backup":
		return c.Revision == nil && c.Service == nil && c.Backup == nil
	case "select", "pull", "rollback":
		return c.Revision != nil && c.Service == nil && c.Backup == nil
	case "upgrade":
		return c.Revision != nil && c.Backup == nil
	case "restart":
		return c.Revision == nil && c.Service != nil && c.Backup == nil
	case "drill":
		return c.Revision == nil && c.Service == nil && c.Backup != nil && versionBackup.MatchString(*c.Backup)
	}
	return false
}

// Re-encode only the public fields. Never proxy host diagnostics, headers,
// arbitrary response keys or error bodies to the dashboard.
type versionJob struct {
	ID         string   `json:"id"`
	Action     string   `json:"action"`
	Actor      string   `json:"actor"`
	Revision   string   `json:"revision"`
	Service    string   `json:"service"`
	Backup     string   `json:"backup"`
	Status     string   `json:"status"`
	StartedAt  string   `json:"started_at"`
	FinishedAt string   `json:"finished_at"`
	Logs       []string `json:"logs"`
}

type versionState struct {
	Current  string `json:"current"`
	Selected string `json:"selected"`
	Previous string `json:"previous"`
	Commits  []struct {
		Revision string `json:"revision"`
		Subject  string `json:"subject"`
		Date     string `json:"date"`
	} `json:"commits"`
	Services []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Health string `json:"health"`
		Image  string `json:"image"`
	} `json:"services"`
	Backups []struct {
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		CreatedAt string `json:"created_at"`
	} `json:"backups"`
	Jobs []versionJob `json:"jobs"`
}

func (j *versionJob) valid() bool {
	return j.ID != "" && j.Actor != "" && j.Action != "" && j.Logs != nil &&
		(j.Status == "running" || j.Status == "succeeded" || j.Status == "failed")
}

func (j *versionJob) redact() {
	for i := range j.Logs {
		j.Logs[i] = security.RedactText(j.Logs[i])
	}
}

func (s *Server) versionsJSON(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		invalidVersionRequest(w, r)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://manager/state", nil)
	var state versionState
	if err != nil || s.versionRequest(req, http.StatusOK, &state) != http.StatusOK ||
		state.Commits == nil || state.Services == nil || state.Backups == nil || state.Jobs == nil {
		versionUnavailable(w, r)
		return
	}
	for i := range state.Commits {
		state.Commits[i].Subject = security.RedactText(state.Commits[i].Subject)
	}
	for i := range state.Jobs {
		if !state.Jobs[i].valid() {
			versionUnavailable(w, r)
			return
		}
		state.Jobs[i].redact()
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) createVersionJob(w http.ResponseWriter, r *http.Request) {
	if !strictJSONRequest(r) {
		invalidVersionRequest(w, r)
		return
	}
	cmd := versionCommand{Actor: userFrom(r.Context()).ID}
	if !decodeAllowedJSONFields(w, r, 1<<10, map[string]any{
		"action": &cmd.Action, "revision": &cmd.Revision, "service": &cmd.Service, "backup": &cmd.Backup,
	}) {
		return
	}
	if !cmd.valid() {
		invalidVersionRequest(w, r)
		return
	}
	data, err := json.Marshal(cmd)
	if err != nil {
		versionUnavailable(w, r)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://manager/jobs", bytes.NewReader(data))
	if err != nil {
		versionUnavailable(w, r)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	var job versionJob
	switch s.versionRequest(req, http.StatusAccepted, &job) {
	case http.StatusAccepted:
		if !job.valid() || job.Action != cmd.Action || job.Actor != cmd.Actor {
			versionUnavailable(w, r)
			return
		}
		job.redact()
		writeJSON(w, http.StatusAccepted, job)
	case http.StatusBadRequest:
		invalidVersionRequest(w, r)
	case http.StatusConflict:
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "version_job_conflict", "已有版本管理任务正在执行，请刷新后查看进度")
	default:
		versionUnavailable(w, r)
	}
}

func (s *Server) versionRequest(req *http.Request, expected int, result any) int {
	if s.versionClient == nil {
		return http.StatusServiceUnavailable
	}
	resp, err := s.versionClient.Do(req)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != expected {
		return resp.StatusCode
	}
	const maxBytes = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(data) > maxBytes || json.Unmarshal(data, result) != nil {
		return http.StatusServiceUnavailable
	}
	return expected
}

func invalidVersionRequest(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, http.StatusBadRequest, "invalid_request_error", "invalid_version_request", "请检查版本管理操作和目标参数")
}

func versionUnavailable(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, http.StatusServiceUnavailable, "upstream_error", "version_service_unavailable", "版本管理服务暂时不可用，请检查宿主机服务和挂载配置")
}
