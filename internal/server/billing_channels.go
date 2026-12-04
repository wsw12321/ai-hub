package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/wsw/codex-gateway/internal/billing"
	"github.com/wsw/codex-gateway/internal/config"
	"github.com/wsw/codex-gateway/internal/httpx"
	"github.com/wsw/codex-gateway/internal/store"
)

type billingChannelRepository interface {
	ListBillingChannels(context.Context) ([]store.BillingChannel, error)
	CreateBillingChannel(context.Context, store.BillingChannelWriteParams) (store.BillingChannel, error)
	UpdateBillingChannel(context.Context, store.BillingChannelWriteParams) (store.BillingChannel, error)
	DeleteBillingChannel(context.Context, store.DeleteBillingChannelParams) error
}

func (s *Server) billingChannelStorage() billingChannelRepository {
	if s.billingChannelRepo != nil {
		return s.billingChannelRepo
	}
	return s.store
}

func (s *Server) billingChannelRoutes() {
	s.mux.Handle("GET /admin/billing/channels", s.requireSession(s.ownerOnly(http.HandlerFunc(s.billingChannels))))
	s.mux.Handle("POST /admin/billing/channels", s.browserOrigin(s.requireRecentVerification(s.ownerOnly(http.HandlerFunc(s.writeBillingChannel)))))
	s.mux.Handle("PUT /admin/billing/channels/{channel_id}", s.browserOrigin(s.requireRecentVerification(s.ownerOnly(http.HandlerFunc(s.writeBillingChannel)))))
	s.mux.Handle("DELETE /admin/billing/channels/{channel_id}", s.browserOrigin(s.requireRecentVerification(s.ownerOnly(http.HandlerFunc(s.deleteBillingChannel)))))
}

func (s *Server) billingChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.billingChannelStorage().ListBillingChannels(r.Context())
	if err != nil {
		s.billingChannelError(w, r, "list billing channels", err)
		return
	}
	if channels == nil {
		channels = []store.BillingChannel{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": channels})
}

func decodeBillingChannelFamilies(raw json.RawMessage) (map[string]store.BillingChannelFamily, error) {
	modelFamilies := config.ModelFamilies()
	familyBodies := make(map[string]*json.RawMessage, len(modelFamilies))
	fields := make(map[string]any, len(modelFamilies))
	for _, family := range modelFamilies {
		body := new(json.RawMessage)
		familyBodies[family.ID] = body
		fields[family.ID] = body
	}
	if err := decodeExactJSONObject(json.NewDecoder(bytes.NewReader(raw)), fields); err != nil {
		return nil, err
	}
	families := make(map[string]store.BillingChannelFamily, len(modelFamilies))
	for _, family := range modelFamilies {
		var enabled *bool
		var multiplier string
		err := decodeExactJSONObject(json.NewDecoder(bytes.NewReader(*familyBodies[family.ID])),
			map[string]any{"enabled": &enabled, "multiplier": &multiplier})
		if err != nil || enabled == nil {
			return nil, store.ErrInvalid
		}
		value, err := billing.ParseMultiplier(multiplier)
		if err != nil {
			return nil, store.ErrInvalid
		}
		families[family.ID] = store.BillingChannelFamily{Enabled: *enabled, Multiplier: value}
	}
	return families, nil
}

func (s *Server) writeBillingChannel(w http.ResponseWriter, r *http.Request) {
	var rawFamilies json.RawMessage
	var name, operationID string
	var revision int64
	fields := map[string]any{"name": &name, "families": &rawFamilies, "operation_id": &operationID}
	updating := r.Method == http.MethodPut
	channelID := r.PathValue("channel_id")
	if updating {
		fields["revision"] = &revision
	}
	if !strictJSONRequest(r) {
		s.billingChannelError(w, r, "decode billing channel", store.ErrInvalid)
		return
	}
	if err := decodeExactJSONFields(r, 32<<10, fields); err != nil {
		badJSON(w, r, err)
		return
	}
	if !validBillingResourceID(operationID) || strings.TrimSpace(name) == "" ||
		updating && (!validBillingResourceID(channelID) || revision < 1) {
		s.billingChannelError(w, r, "decode billing channel", store.ErrInvalid)
		return
	}
	families, err := decodeBillingChannelFamilies(rawFamilies)
	if err != nil {
		s.billingChannelError(w, r, "decode billing channel", store.ErrInvalid)
		return
	}
	params := store.BillingChannelWriteParams{
		BillingWriteParams: s.billingWriteParams(r, operationID, "渠道配置变更"), ChannelID: channelID,
		Name: name, Families: families, Revision: revision,
	}
	var channel store.BillingChannel
	if updating {
		channel, err = s.billingChannelStorage().UpdateBillingChannel(r.Context(), params)
	} else {
		channel, err = s.billingChannelStorage().CreateBillingChannel(r.Context(), params)
	}
	if err != nil {
		s.billingChannelError(w, r, "save billing channel", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": channel})
}

func (s *Server) deleteBillingChannel(w http.ResponseWriter, r *http.Request) {
	channelID := r.PathValue("channel_id")
	var operationID string
	var revision int64
	if !strictJSONRequest(r) || !validBillingResourceID(channelID) {
		s.billingChannelError(w, r, "decode billing channel deletion", store.ErrInvalid)
		return
	}
	fields := map[string]any{"operation_id": &operationID, "revision": &revision}
	if err := decodeExactJSONFields(r, 32<<10, fields); err != nil {
		badJSON(w, r, err)
		return
	}
	if revision < 1 || !validBillingResourceID(operationID) {
		s.billingChannelError(w, r, "decode billing channel deletion", store.ErrInvalid)
		return
	}
	if err := s.billingChannelStorage().DeleteBillingChannel(r.Context(), store.DeleteBillingChannelParams{
		BillingWriteParams: s.billingWriteParams(r, operationID, "删除渠道"), ChannelID: channelID, Revision: revision,
	}); err != nil {
		s.billingChannelError(w, r, "delete billing channel", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) billingChannelError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	switch {
	case errors.Is(err, store.ErrDefaultBillingChannel):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "default_billing_channel", "默认渠道只允许修改倍率")
	case errors.Is(err, store.ErrBillingChannelInUse):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_channel_in_use", "仍有套餐引用此渠道，无法删除")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, r, http.StatusConflict, "invalid_request_error", "billing_channel_conflict", "渠道已变更或名称已存在，请刷新后重试")
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "invalid_request_error", "billing_channel_not_found", "渠道不存在")
	case errors.Is(err, store.ErrInvalid):
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid_request_error", "invalid_billing_channel", "渠道参数无效")
	default:
		internalError(s, w, r, operation, err)
	}
}
