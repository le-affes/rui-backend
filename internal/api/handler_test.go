package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/service"
)

type authStub struct {
	p   identity.Principal
	err error
}

func (a authStub) Authenticate(context.Context, *http.Request) (identity.Principal, error) {
	return a.p, a.err
}

type viewStub struct {
	data map[string]service.View
	err  error
}

func (s viewStub) ReadView(_ context.Context, p identity.Principal) (service.View, error) {
	if s.err != nil {
		return service.View{}, s.err
	}
	return s.data[p.Subject], nil
}

func makeHandler(t *testing.T, a authStub, r viewStub) *Handler {
	t.Helper()
	f, err := service.NewFinance(r, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(a, f)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func request(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestReadRoutesUseAuthenticatedIdentityAndDontCache(t *testing.T) {
	a := identity.Principal{Issuer: "i", Subject: "alice"}
	b := identity.Principal{Issuer: "i", Subject: "bob"}
	data := map[string]service.View{
		"alice": {Revision: "a", Entries: []domain.Entry{{ID: "a", Name: "A", Kind: "income", Amount: 10001, Frequency: "once", Start: "2026-12"}}},
		"bob":   {Revision: "b", Entries: []domain.Entry{{ID: "b", Name: "B", Kind: "income", Amount: 900, Frequency: "once", Start: "2026-12"}}},
	}
	h := makeHandler(t, authStub{p: a}, viewStub{data: data})
	w := request(h, "GET", "/api/v1/planning/2026-12?user=bob")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var plan service.Planning
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || plan.Income != 10001 || plan.Revision != "a" {
		t.Fatalf("%+v %v", plan, err)
	}
	h = makeHandler(t, authStub{p: b}, viewStub{data: data})
	w = request(h, "GET", "/api/v1/export")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"version":1`) || strings.Contains(w.Body.String(), `"id":"a"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Header())
	}
}

func TestErrorsAreConsistentAndDoNotLeakDetails(t *testing.T) {
	p := identity.Principal{Issuer: "i", Subject: "s"}
	data := map[string]service.View{"s": {Revision: "r"}}
	for _, tc := range []struct {
		auth         authStub
		reader       viewStub
		method, path string
		status       int
		code         string
	}{
		{authStub{err: service.ErrUnauthorized}, viewStub{}, "GET", "/api/v1/export", 401, "unauthorized"},
		{authStub{err: service.ErrForbidden}, viewStub{}, "GET", "/api/v1/export", 403, "forbidden"},
		{authStub{p: p}, viewStub{data: data}, "GET", "/api/v1/planning/2026-13", 400, "invalid_request"},
		{authStub{p: p}, viewStub{data: data}, "GET", "/api/v1/analysis/expenses?from=2026-01&from=2026-02&to=2026-12", 400, "invalid_request"},
		{authStub{p: p}, viewStub{err: service.ErrConflict}, "GET", "/api/v1/export", 409, "conflict"},
		{authStub{p: p}, viewStub{err: errors.New("private database detail")}, "GET", "/api/v1/export", 500, "internal_error"},
		{authStub{p: p}, viewStub{data: data}, "POST", "/api/v1/export", 405, "method_not_allowed"},
		{authStub{p: p}, viewStub{data: data}, "GET", "/api/v1/session/activity", 404, "not_found"},
	} {
		w := request(makeHandler(t, tc.auth, tc.reader), tc.method, tc.path)
		var body errorBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != tc.status || body.Code != tc.code || strings.Contains(w.Body.String(), "private database detail") {
			t.Fatalf("%s: %d %s, %v", tc.path, w.Code, w.Body.String(), err)
		}
	}
	if _, err := NewHandler(nil, nil); err == nil {
		t.Fatal("accepted nil dependencies")
	}
}

func TestEntryAndCategoryPaginationAndCursorIsolation(t *testing.T) {
	p := identity.Principal{Issuer: "i", Subject: "alice"}
	view := service.View{Revision: "v1", Categories: domain.Defaults(), Entries: []domain.Entry{
		{ID: "a", Name: "A", Kind: "income", Amount: 100, Frequency: "once", Start: "2026-12"},
		{ID: "b", Name: "B", Kind: "expense", Amount: 200, Frequency: "monthly", Start: "2026-01", PaidMonths: []domain.Month{"2026-12"}},
	}}
	data := map[string]service.View{"alice": view, "bob": view}
	h := makeHandler(t, authStub{p: p}, viewStub{data: data})
	w := request(h, "GET", "/api/v1/entries?month=2026-12&limit=1")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var first service.EntryPage
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatalf("%+v %v", first, err)
	}
	path := "/api/v1/entries?month=2026-12&limit=1&cursor=" + url.QueryEscape(*first.NextCursor)
	w = request(h, "GET", path)
	var second service.EntryPage
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil || w.Code != 200 || len(second.Items) != 1 || second.Items[0].ID != "b" || len(second.Items[0].MarkedMonths) != 1 || second.NextCursor != nil {
		t.Fatalf("%d %+v %v", w.Code, second, err)
	}
	other := makeHandler(t, authStub{p: identity.Principal{Issuer: "i", Subject: "bob"}}, viewStub{data: data})
	if w = request(other, "GET", path); w.Code != 400 {
		t.Fatalf("cursor accepted for other user: %d", w.Code)
	}
	view.Revision = "v2"
	data["alice"] = view
	if w = request(h, "GET", path); w.Code != 409 {
		t.Fatalf("changed page: %d %s", w.Code, w.Body.String())
	}
	if w = request(h, "GET", "/api/v1/categories?limit=2"); w.Code != 200 || !strings.Contains(w.Body.String(), `"nextCursor"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, invalid := range []string{"/api/v1/entries?limit=0", "/api/v1/entries?limit=1&limit=2", "/api/v1/entries?month=2026-99"} {
		if w = request(h, "GET", invalid); w.Code != 400 {
			t.Fatalf("%s: %d", invalid, w.Code)
		}
	}
}

type periodStoreStub struct{ err error }

func (s *periodStoreStub) GetPeriod(context.Context, identity.Principal, domain.Month) (service.PeriodVersion, error) {
	return service.PeriodVersion{Epoch: "epoch", IsDefault: true}, s.err
}
func (s *periodStoreStub) PutPeriod(_ context.Context, _ identity.Principal, _ domain.Month, epoch string, revision int64, value *domain.Period, _ string) (service.PeriodVersion, error) {
	if s.err != nil {
		return service.PeriodVersion{}, s.err
	}
	v := service.PeriodVersion{Epoch: epoch, Revision: revision + 1, IsDefault: value == nil}
	if value != nil {
		v.Value = *value
	}
	return v, nil
}

func TestPeriodHTTPValidationAndUnknownOutcome(t *testing.T) {
	p := identity.Principal{Issuer: "issuer", Subject: "subject"}
	f, _ := service.NewFinance(viewStub{}, []byte("0123456789abcdef0123456789abcdef"))
	store := &periodStoreStub{}
	periods, _ := service.NewPeriods(store, []byte("0123456789abcdef0123456789abcdef"))
	h, err := NewHandler(authStub{p: p}, f, periods)
	if err != nil {
		t.Fatal(err)
	}
	w := request(h, "GET", "/api/v1/periods/2026-12")
	var initial service.PeriodResponse
	if err = json.Unmarshal(w.Body.Bytes(), &initial); w.Code != 200 || err != nil || initial.Revision == "" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	put := func(body, token, op, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "/api/v1/periods/2026-12", strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		if token != "" {
			r.Header.Set("X-Expected-Revision", token)
		}
		if op != "" {
			r.Header.Set("Idempotency-Key", op)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	body := `{"from":"2026-12-02","to":"2026-12-31"}`
	for _, bad := range []struct{ body, token, op, contentType string }{
		{body, "", "op", "application/json"},
		{body, initial.Revision, "", "application/json"},
		{body, initial.Revision, "op", "text/plain"},
		{body + `{}`, initial.Revision, "op", "application/json"},
		{`{"from":"2026-12-02","to":"2026-12-31","extra":1}`, initial.Revision, "op", "application/json"},
	} {
		if w = put(bad.body, bad.token, bad.op, bad.contentType); w.Code != 400 {
			t.Fatalf("invalid request: %d %s", w.Code, w.Body.String())
		}
	}
	if w = put(body, initial.Revision, "op", "application/json"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	store.err = service.ErrOutcomeUnknown
	if w = put(body, initial.Revision, "op", "application/json"); w.Code != 503 || !strings.Contains(w.Body.String(), "outcome_unknown") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

type commandStoreStub struct {
	service.CommandStore
	saved service.EntryVersion
	err   error
}

func (s *commandStoreStub) Epoch(context.Context, identity.Principal) (string, error) {
	return "epoch", nil
}
func (s *commandStoreStub) SaveEntry(_ context.Context, _ identity.Principal, epoch string, previous *service.EntryVersion, entry domain.Entry, _ string) (service.EntryVersion, error) {
	if s.err != nil {
		return service.EntryVersion{}, s.err
	}
	s.saved = service.EntryVersion{Entry: entry, Revision: 1, ExclusionEpoch: 1, Epoch: epoch}
	return s.saved, nil
}
func TestCommandHTTPValidationAndIdentityBinding(t *testing.T) {
	p := identity.Principal{Issuer: "issuer", Subject: "alice"}
	f, _ := service.NewFinance(viewStub{}, []byte("0123456789abcdef0123456789abcdef"))
	store := &commandStoreStub{}
	commands, _ := service.NewCommands(store, []byte("0123456789abcdef0123456789abcdef"))
	h, err := NewHandlerWithCommands(authStub{p: p}, f, nil, commands)
	if err != nil {
		t.Fatal(err)
	}
	w := request(h, "GET", "/api/v1/write-context")
	var contextValue service.WriteContext
	if err = json.Unmarshal(w.Body.Bytes(), &contextValue); w.Code != 200 || err != nil || contextValue.Revision == "" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	call := func(handler *Handler, body, token, op string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/entries", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Expected-Revision", token)
		r.Header.Set("Idempotency-Key", op)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	body := `{"name":"Synthetic","kind":"income","amount":100,"frequency":"once","start":"2026-12"}`
	w = call(h, body, contextValue.Revision, "operation")
	var result service.EntryResource
	if err = json.Unmarshal(w.Body.Bytes(), &result); w.Code != 201 || err != nil || result.Entry.ID == "" || result.Revision == "" {
		t.Fatalf("%d %s %v", w.Code, w.Body.String(), err)
	}
	other, _ := NewHandlerWithCommands(authStub{p: identity.Principal{Issuer: "issuer", Subject: "bob"}}, f, nil, commands)
	if w = call(other, body, contextValue.Revision, "other"); w.Code != 400 {
		t.Fatalf("accepted another identity's revision: %d", w.Code)
	}
	if w = call(h, body, contextValue.Revision+"x", "other"); w.Code != 400 {
		t.Fatalf("accepted modified revision: %d", w.Code)
	}
	if w = call(h, body, contextValue.Revision, ""); w.Code != 400 {
		t.Fatalf("accepted missing idempotency key: %d", w.Code)
	}
	if w = call(h, `{"unknown":true}`, contextValue.Revision, "other"); w.Code != 400 {
		t.Fatalf("accepted unknown field: %d", w.Code)
	}
	store.err = service.ErrOutcomeUnknown
	if w = call(h, body, contextValue.Revision, "operation"); w.Code != 503 || !strings.Contains(w.Body.String(), "outcome_unknown") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
