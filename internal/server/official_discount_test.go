package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wsw/codex-gateway/internal/store"
)

const officialDiscountTestBody = `{"enabled":true,"ratio":"0.80","revision":3,"operation_id":"` + planTestOperationID + `"}`

type officialDiscountTestRepository struct {
	writes     []store.OfficialDiscountWriteParams
	reads      int
	discount   store.OfficialDiscount
	promotions store.BillingPromotions
	err        error
}

func (r *officialDiscountTestRepository) SetOfficialDiscount(_ context.Context, p store.OfficialDiscountWriteParams) (store.OfficialDiscount, error) {
	r.writes = append(r.writes, p)
	if r.err != nil {
		return store.OfficialDiscount{}, r.err
	}
	return store.OfficialDiscount{Enabled: p.Enabled, Ratio: p.Ratio, Revision: p.Revision + 1, UpdatedAt: p.At}, nil
}

func (r *officialDiscountTestRepository) OfficialDiscount(context.Context) (store.OfficialDiscount, error) {
	r.reads++
	return r.discount, r.err
}

func (r *officialDiscountTestRepository) BillingPromotions(context.Context) (store.BillingPromotions, error) {
	r.reads++
	return r.promotions, r.err
}

func TestOfficialDiscountWriteRouteEnforcesBrowserSessionRecentVerificationAndOwner(t *testing.T) {
	for _, test := range []struct {
		name, origin, site, role, code string
		cookie, verified               bool
		age                            time.Duration
		status                         int
	}{
		{name: "no origin", code: "invalid_origin", status: 403},
		{name: "foreign origin", origin: "https://foreign.example", code: "invalid_origin", status: 403},
		{name: "cross site", origin: "https://gateway.example", site: "cross-site", code: "cross_site_request", status: 403},
		{name: "no session", origin: "https://gateway.example", code: "session_required", status: 401},
		{name: "unverified owner", origin: "https://gateway.example", cookie: true, role: store.UserRoleOwner, code: "recent_identity_verification_required", status: 403},
		{name: "expired verification", origin: "https://gateway.example", cookie: true, role: store.UserRoleOwner, verified: true, age: 6 * time.Minute, code: "recent_identity_verification_required", status: 403},
		{name: "verified member", origin: "https://gateway.example", cookie: true, role: store.UserRoleMember, verified: true, code: "owner_required", status: 403},
		{name: "verified owner", origin: "https://gateway.example", cookie: true, role: store.UserRoleOwner, verified: true, code: "official_discount", status: 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			var verified *time.Time
			if test.verified {
				at := time.Now().Add(-test.age)
				verified = &at
			}
			s, conn := newBillingSourceTestServer(t, test.role, verified)
			repo := &officialDiscountTestRepository{}
			s.officialDiscountRepo = repo
			r := billingPlanTestRequest(http.MethodPut, "/admin/billing/official-discount", officialDiscountTestBody)
			r.Header.Set("Origin", test.origin)
			r.Header.Set("Sec-Fetch-Site", test.site)
			if test.cookie {
				addBillingSourceTestSession(t, r)
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) || len(conn.writes) != 0 {
				t.Fatalf("status=%d body=%s writes=%v", w.Code, w.Body, conn.writes)
			}
			if wantWrites := map[bool]int{true: 1, false: 0}[test.status == http.StatusOK]; len(repo.writes) != wantWrites {
				t.Fatalf("storage writes = %d, want %d", len(repo.writes), wantWrites)
			}
		})
	}
	// Other write methods on the path are not routed.
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, nil)
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		r := billingPlanTestRequest(method, "/admin/billing/official-discount", officialDiscountTestBody)
		addBillingSourceTestSession(t, r)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s accepted: %d %s", method, w.Code, w.Body)
		}
	}
}

func newOfficialDiscountTestServer(t *testing.T) (*Server, *officialDiscountTestRepository) {
	t.Helper()
	now := time.Now()
	s, _ := newBillingSourceTestServer(t, store.UserRoleOwner, &now)
	repo := &officialDiscountTestRepository{}
	s.officialDiscountRepo = repo
	return s, repo
}

func serveOfficialDiscount(t *testing.T, s *Server, body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := billingPlanTestRequest(http.MethodPut, "/admin/billing/official-discount", body)
	addBillingSourceTestSession(t, r)
	if mutate != nil {
		mutate(r)
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}

func TestOfficialDiscountWriteUsesSessionIdentityAndCanonicalRatio(t *testing.T) {
	s, repo := newOfficialDiscountTestServer(t)
	w := serveOfficialDiscount(t, s, officialDiscountTestBody, nil)
	if w.Code != http.StatusOK || len(repo.writes) != 1 {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	p := repo.writes[0]
	if !p.Enabled || p.Ratio != "0.8" || p.Revision != 3 || p.OperationID != planTestOperationID ||
		p.ActorUserID != "self-1" || p.ActorSessionID != "session-1" || p.Reason != "官方折扣变更" || p.At.IsZero() {
		t.Fatalf("write parameters: %+v", p)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("billing response must not be cached")
	}
	var body map[string]map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body) != 1 {
		t.Fatalf("response: %s %v", w.Body, err)
	}
	got := body["official_discount"]
	if got["enabled"] != true || got["ratio"] != "0.8" || got["revision"] != float64(4) || got["updated_at"] == nil || len(got) != 4 {
		t.Fatalf("response discount: %v", got)
	}
	disable := strings.Replace(strings.Replace(officialDiscountTestBody, `"enabled":true`, `"enabled":false`, 1), `"0.80"`, `"1.000000"`, 1)
	if w := serveOfficialDiscount(t, s, disable, nil); w.Code != http.StatusOK || repo.writes[1].Enabled || repo.writes[1].Ratio != "1" {
		t.Fatalf("disable: %d %s %+v", w.Code, w.Body, repo.writes)
	}
}

func TestOfficialDiscountWriteRejectsLooseInput(t *testing.T) {
	body := officialDiscountTestBody
	replace := func(old, new string) string { return strings.Replace(body, old, new, 1) }
	for _, test := range []struct {
		name, body, code string
		status           int
	}{
		{"enabled missing", replace(`"enabled":true,`, ""), "invalid_json", 400},
		{"ratio missing", replace(`"ratio":"0.80",`, ""), "invalid_json", 400},
		{"revision missing", replace(`"revision":3,`, ""), "invalid_json", 400},
		{"operation missing", replace(`,"operation_id":"`+planTestOperationID+`"`, ""), "invalid_json", 400},
		{"extra field", strings.TrimSuffix(body, "}") + `,"reason":"x"}`, "invalid_json", 400},
		{"duplicate field", strings.TrimSuffix(body, "}") + `,"enabled":false}`, "invalid_json", 400},
		{"case folded field", replace(`"enabled"`, `"Enabled"`), "invalid_json", 400},
		{"trailing value", body + `{}`, "invalid_json", 400},
		{"not an object", `[]`, "invalid_json", 400},
		{"enabled string", replace(`"enabled":true`, `"enabled":"true"`), "invalid_json", 400},
		{"ratio number", replace(`"ratio":"0.80"`, `"ratio":0.8`), "invalid_json", 400},
		{"revision string", replace(`"revision":3`, `"revision":"3"`), "invalid_json", 400},
		{"enabled null", replace(`"enabled":true`, `"enabled":null`), "invalid_official_discount", 400},
		{"ratio null", replace(`"ratio":"0.80"`, `"ratio":null`), "invalid_official_discount", 400},
		{"revision null", replace(`"revision":3`, `"revision":null`), "invalid_official_discount", 400},
		{"revision zero", replace(`"revision":3`, `"revision":0`), "invalid_official_discount", 400},
		{"revision negative", replace(`"revision":3`, `"revision":-1`), "invalid_official_discount", 400},
		{"ratio zero", replace(`"0.80"`, `"0"`), "invalid_official_discount", 400},
		{"ratio above one", replace(`"0.80"`, `"1.000001"`), "invalid_official_discount", 400},
		{"ratio seven decimals", replace(`"0.80"`, `"0.1234567"`), "invalid_official_discount", 400},
		{"ratio negative", replace(`"0.80"`, `"-0.5"`), "invalid_official_discount", 400},
		{"ratio padded", replace(`"0.80"`, `" 0.5"`), "invalid_official_discount", 400},
		{"ratio text", replace(`"0.80"`, `"abc"`), "invalid_official_discount", 400},
		{"operation invalid", replace(planTestOperationID, "invalid-id"), "invalid_official_discount", 400},
		{"operation upper case", replace(planTestOperationID, strings.ToUpper(planTestOperationID)), "invalid_official_discount", 400},
		{"oversized", strings.TrimSuffix(body, "}") + strings.Repeat(" ", 2<<10) + "}", "request_too_large", 413},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, repo := newOfficialDiscountTestServer(t)
			w := serveOfficialDiscount(t, s, test.body, nil)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) || len(repo.writes) != 0 {
				t.Fatalf("status=%d body=%s writes=%+v", w.Code, w.Body, repo.writes)
			}
		})
	}
	for name, mutate := range map[string]func(*http.Request){
		"no content type": func(r *http.Request) { r.Header.Del("Content-Type") },
		"text body":       func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"query":           func(r *http.Request) { r.URL.RawQuery = "enabled=false" },
	} {
		t.Run(name, func(t *testing.T) {
			s, repo := newOfficialDiscountTestServer(t)
			w := serveOfficialDiscount(t, s, body, mutate)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_official_discount") || len(repo.writes) != 0 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
}

func TestOfficialDiscountWriteErrorMapping(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{store.ErrBillingOperationCleaned, 409, "billing_operation_cleaned"},
		{fmt.Errorf("claim: %w", store.ErrBillingOperationCleaned), 409, "billing_operation_cleaned"},
		{store.ErrConflict, 409, "official_discount_conflict"},
		{fmt.Errorf("official discount revision changed: %w", store.ErrConflict), 409, "official_discount_conflict"},
		{store.ErrInvalid, 400, "invalid_official_discount"},
		{store.ErrNotFound, 500, "internal_error"},
		{errors.New("database unavailable"), 500, "internal_error"},
	} {
		t.Run(test.code+test.err.Error(), func(t *testing.T) {
			s, repo := newOfficialDiscountTestServer(t)
			repo.err = test.err
			w := serveOfficialDiscount(t, s, officialDiscountTestBody, nil)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) || strings.Contains(w.Body.String(), "database unavailable") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
	// A server without storage fails closed rather than panicking.
	s := &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w := httptest.NewRecorder()
	s.setOfficialDiscount(w, billingPlanTestRequest(http.MethodPut, "/admin/billing/official-discount", officialDiscountTestBody))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("nil storage: %d %s", w.Code, w.Body)
	}
}

func TestPromotionsStateFailsClosed(t *testing.T) {
	updated := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	discount := &store.OfficialDiscount{Enabled: true, Ratio: "0.85", Revision: 3, UpdatedAt: updated}
	channel := &store.BillingChannel{ID: planTestChannelID, Name: "默认渠道", IsDefault: true, Revision: 2,
		Families: map[string]store.BillingChannelFamily{"gpt": {Enabled: true, Multiplier: "0.800000000000"}}}
	repo := &officialDiscountTestRepository{promotions: store.BillingPromotions{OfficialDiscount: discount, DefaultChannel: channel}}
	s := &Server{officialDiscountRepo: repo}
	state := s.promotionsState(context.Background())
	if !reflect.DeepEqual(state, adminPromotionsState{OfficialDiscount: discount, DefaultChannel: channel}) {
		t.Fatalf("promotions = %+v", state)
	}
	body, err := json.Marshal(state)
	if err != nil || string(body) != `{"official_discount":{"enabled":true,"ratio":"0.85","revision":3,"updated_at":"2026-12-04T08:00:00Z"},`+
		`"default_channel":{"id":"`+planTestChannelID+`","name":"默认渠道","is_default":true,"families":{"gpt":{"enabled":true,"multiplier":"0.800000000000"}},"revision":2}}` {
		t.Fatalf("promotions JSON = %s, %v", body, err)
	}

	repo.err = errors.New("database unavailable")
	if state := s.promotionsState(context.Background()); state != (adminPromotionsState{}) {
		t.Fatalf("failed read leaked promotions: %+v", state)
	}
	if body, err := json.Marshal(s.promotionsState(context.Background())); err != nil || string(body) != `{}` {
		t.Fatalf("failed read JSON = %s, %v", body, err)
	}
	if state := (&Server{}).promotionsState(context.Background()); state != (adminPromotionsState{}) {
		t.Fatalf("nil storage promotions: %+v", state)
	}
	if (&Server{}).officialDiscountView(context.Background()) != nil {
		t.Fatal("nil storage produced a catalog discount")
	}
}

func TestBillingPlansCatalogIncludesReadableOfficialDiscount(t *testing.T) {
	updated := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"readable", nil, `{"official_discount":{"enabled":true,"ratio":"0.85","revision":3,"updated_at":"2026-12-04T08:00:00Z"},"plans":[]}`},
		{"unreadable", errors.New("database unavailable"), `{"plans":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _ := newBillingSourceTestServer(t, store.UserRoleMember, nil)
			s.billingPlanRepo = &billingPlanTestRepository{}
			repo := &officialDiscountTestRepository{err: test.err,
				discount: store.OfficialDiscount{Enabled: true, Ratio: "0.85", Revision: 3, UpdatedAt: updated}}
			s.officialDiscountRepo = repo
			r := billingPlanTestRequest(http.MethodGet, "/admin/billing/plans", "")
			addBillingSourceTestSession(t, r)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != test.want || repo.reads != 1 {
				t.Fatalf("status=%d body=%s reads=%d", w.Code, w.Body, repo.reads)
			}
		})
	}
	// A failed catalog read does not consult the discount.
	s, _ := newBillingSourceTestServer(t, store.UserRoleMember, nil)
	s.billingPlanRepo = &billingPlanTestRepository{err: errors.New("database unavailable")}
	repo := &officialDiscountTestRepository{}
	s.officialDiscountRepo = repo
	r := billingPlanTestRequest(http.MethodGet, "/admin/billing/plans", "")
	addBillingSourceTestSession(t, r)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError || repo.reads != 0 {
		t.Fatalf("failed catalog: %d %s reads=%d", w.Code, w.Body, repo.reads)
	}
}
