package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"rui/internal/api"
	"rui/internal/auth"
	"rui/internal/identity"
	"rui/internal/service"
	"rui/internal/session"
)

type verifier struct{ principal identity.Principal }

func (v verifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	if token != "verified-test-token" {
		return identity.Principal{}, errors.New("invalid")
	}
	return v.principal, nil
}

type reader struct{}

func (reader) ReadView(context.Context, identity.Principal) (service.View, error) {
	return service.View{Revision: "test-revision"}, nil
}

type guard struct{}

func (guard) CheckActive(context.Context, identity.Principal) error { return nil }

func TestVerifierSessionAndSyncHTTP(t *testing.T) {
	p := identity.Principal{Issuer: "issuer", Subject: "alice"}
	sessions := session.NewMemory()
	device, err := sessions.Start(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(verifier{p}, sessions, guard{})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := service.NewFinance(reader{}, []byte("0123456789abcdef0123456789abcdef"))
	h, err := api.NewHandler(a, f)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, bearer, deviceToken string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("X-Device-Session", deviceToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request("GET", "/api/v1/sync/revision?user=bob", "verified-test-token", device)
	if w.Code != http.StatusOK || w.Body.String() != `{"revision":"test-revision"}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w = request("GET", "/api/v1/sync/revision", "unverified", device); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w = request("POST", "/api/v1/session/activity", "verified-test-token", device); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if err = sessions.Revoke(context.Background(), p, device); err != nil {
		t.Fatal(err)
	}
	if w = request("GET", "/api/v1/sync/revision", "verified-test-token", device); w.Code != 401 {
		t.Fatal(w.Code)
	}
}
