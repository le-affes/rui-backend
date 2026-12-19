package devserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDevelopmentAccountJourney(t *testing.T) {
	makeServer := func() *http.Server {
		server, err := New("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret)
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	post := func(server *http.Server, path, body string, credentials map[string]string, status int) map[string]string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if credentials != nil {
			r.Header.Set("Authorization", "Bearer "+credentials["bearer"])
			r.Header.Set("X-Device-Session", credentials["deviceSession"])
		}
		w := httptest.NewRecorder()
		server.Handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got %d want %d", path, w.Code, status)
		}
		result := map[string]string{}
		if status != 204 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid response")
		}
		return result
	}
	check := func(server *http.Server, credentials map[string]string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/export", nil)
		r.Header.Set("Authorization", "Bearer "+credentials["bearer"])
		r.Header.Set("X-Device-Session", credentials["deviceSession"])
		w := httptest.NewRecorder()
		server.Handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("export: got %d want %d", w.Code, status)
		}
	}
	server := makeServer()
	const signup = `{"name":"Pessoa fictícia","email":"conta@example.invalid","password":"senha-ficticia"}`
	const login = `{"email":"conta@example.invalid","password":"senha-ficticia"}`
	first := post(server, "/_dev/register", signup, nil, 201)
	second := post(server, "/_dev/login", login, nil, 200)
	if first["deviceSession"] == second["deviceSession"] || first["name"] != "Pessoa fictícia" {
		t.Fatal("invalid sessions")
	}
	check(server, first, 200)
	check(server, second, 200)
	post(server, "/_dev/logout", "", first, 204)
	check(server, first, 401)
	check(server, second, 200)
	post(server, "/_dev/register", signup, nil, 409)
	post(server, "/_dev/login", `{"email":"conta@example.invalid","password":"senha-errada"}`, nil, 401)
	other := post(server, "/_dev/register", `{"name":"Outra","email":"outra@example.invalid","password":"senha-ficticia"}`, nil, 201)
	check(server, map[string]string{"bearer": other["bearer"], "deviceSession": second["deviceSession"]}, 401)
	restarted := makeServer()
	check(restarted, second, 401)
	post(restarted, "/_dev/login", login, nil, 401)
	post(restarted, "/_dev/register", signup, nil, 201)
}
