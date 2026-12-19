package devserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rui/internal/service"
)

const testSecret = "synthetic-test-secret-0123456789"

func TestServerRefusesProductionAndNonLoopback(t *testing.T) {
	for _, tc := range []struct{ mode, address, opt, secret string }{
		{"production", "127.0.0.1:8080", "INSECURE_SYNTHETIC_ONLY", testSecret},
		{"development", "0.0.0.0:8080", "INSECURE_SYNTHETIC_ONLY", testSecret},
		{"development", "127.0.0.1:8080", "", testSecret},
		{"development", "127.0.0.1:8080", "INSECURE_SYNTHETIC_ONLY", "short"},
	} {
		if _, err := New(tc.mode, tc.address, tc.opt, tc.secret); err == nil {
			t.Fatalf("unsafe configuration accepted: %+v", tc)
		}
	}
}

func TestSyntheticServerSessionAndPeriod(t *testing.T) {
	server, err := New("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, device, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testSecret)
		if device != "" {
			r.Header.Set("X-Device-Session", device)
		}
		w := httptest.NewRecorder()
		server.Handler.ServeHTTP(w, r)
		return w
	}
	if w := call("GET", "/api/v1/sync/revision", "", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := call("POST", "/_dev/session", "", "")
	var issued struct {
		DeviceSession string `json:"deviceSession"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &issued); w.Code != 200 || err != nil || issued.DeviceSession == "" {
		t.Fatalf("%d %v", w.Code, err)
	}
	w = call("GET", "/api/v1/periods/2026-12", issued.DeviceSession, "")
	var period service.PeriodResponse
	if err = json.Unmarshal(w.Body.Bytes(), &period); w.Code != 200 || err != nil || !period.IsDefault {
		t.Fatalf("%d %v", w.Code, err)
	}
	r := httptest.NewRequest("PUT", "/api/v1/periods/2026-12", strings.NewReader(`{"from":"2026-12-02","to":"2026-12-31"}`))
	r.Header.Set("Authorization", "Bearer "+testSecret)
	r.Header.Set("X-Device-Session", issued.DeviceSession)
	r.Header.Set("X-Expected-Revision", period.Revision)
	r.Header.Set("Idempotency-Key", "test-update")
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	server.Handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = call("GET", "/api/v1/planning/2026-12", issued.DeviceSession, "")
	var planning service.Planning
	if err = json.Unmarshal(w.Body.Bytes(), &planning); w.Code != 200 || err != nil || planning.Period.From != "2026-12-02" {
		t.Fatalf("%d %s %v", w.Code, w.Body.String(), err)
	}
}
