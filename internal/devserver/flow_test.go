package devserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"rui/internal/domain"
	"rui/internal/service"
)

type localClient struct {
	t             *testing.T
	base, session string
	client        *http.Client
}

func (c *localClient) call(method, path, body, revision, op string) (int, []byte) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testSecret)
	if c.session != "" {
		req.Header.Set("X-Device-Session", c.session)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if revision != "" {
		req.Header.Set("X-Expected-Revision", revision)
	}
	if op != "" {
		req.Header.Set("Idempotency-Key", op)
	}
	response, err := c.client.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer response.Body.Close()
	var buf bytes.Buffer
	if _, err = buf.ReadFrom(response.Body); err != nil {
		c.t.Fatal(err)
	}
	return response.StatusCode, buf.Bytes()
}

func decodeResponse[T any](t *testing.T, code, expected int, data []byte) T {
	t.Helper()
	if code != expected {
		t.Fatalf("HTTP status %d, expected %d; body %s", code, expected, string(data))
	}
	var value T
	if len(data) > 0 {
		if err := json.Unmarshal(data, &value); err != nil {
			t.Fatal(err)
		}
	}
	return value
}

func TestLocalServerCompleteFinancialFlow(t *testing.T) {
	server, err := NewWithOrigin("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret, "http://127.0.0.1:5173")
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler)
	defer httpServer.Close()
	c := &localClient{t: t, base: httpServer.URL, client: httpServer.Client()}
	code, data := c.call("POST", "/_dev/session", "", "", "")
	issued := decodeResponse[struct {
		DeviceSession string `json:"deviceSession"`
	}](t, code, 200, data)
	if issued.DeviceSession == "" {
		t.Fatal("missing synthetic session")
	}
	c.session = issued.DeviceSession
	code, data = c.call("GET", "/api/v1/sync/revision", "", "", "")
	initialSync := decodeResponse[struct {
		Revision string `json:"revision"`
	}](t, code, 200, data)
	code, data = c.call("GET", "/api/v1/write-context", "", "", "")
	write := decodeResponse[service.WriteContext](t, code, 200, data)
	categoryBody := `{"name":"Casa fictícia","kind":"expense","icon":"house","color":"#5489b8"}`
	code, data = c.call("POST", "/api/v1/categories", categoryBody, write.Revision, "category-create")
	category := decodeResponse[service.CategoryResource](t, code, 201, data)
	code, data = c.call("POST", "/api/v1/categories", categoryBody, write.Revision, "category-create")
	replayedCategory := decodeResponse[service.CategoryResource](t, code, 201, data)
	if category.Category.ID != replayedCategory.Category.ID {
		t.Fatal("idempotent category changed ID")
	}
	code, _ = c.call("POST", "/api/v1/categories", strings.Replace(categoryBody, "Casa fictícia", "Outro nome", 1), write.Revision, "category-create")
	if code != 409 {
		t.Fatalf("reused key with changed request: %d", code)
	}
	categoryEdit := `{"name":"Casa editada","kind":"expense","icon":"house","color":"#5489b8"}`
	code, data = c.call("PUT", "/api/v1/categories/"+category.Category.ID, categoryEdit, category.Revision, "category-edit")
	category = decodeResponse[service.CategoryResource](t, code, 200, data)
	code, data = c.call("GET", "/api/v1/categories/"+category.Category.ID, "", "", "")
	if got := decodeResponse[service.CategoryResource](t, code, 200, data); got.Category.Name != "Casa editada" {
		t.Fatal("category update was not stored")
	}
	body := fmt.Sprintf(`{"name":"Aluguel fictício","kind":"expense","amount":20000,"frequency":"monthly","start":"2026-01","categoryId":%q}`, category.Category.ID)
	code, data = c.call("POST", "/api/v1/entries", body, write.Revision, "entry-create")
	entry := decodeResponse[service.EntryResource](t, code, 201, data)
	code, data = c.call("POST", "/api/v1/entries", body, write.Revision, "entry-create")
	if replay := decodeResponse[service.EntryResource](t, code, 201, data); replay.Entry.ID != entry.Entry.ID {
		t.Fatal("idempotent entry changed ID")
	}
	code, data = c.call("GET", "/api/v1/planning/2026-12", "", "", "")
	initialPlan := decodeResponse[service.Planning](t, code, 200, data)
	if initialPlan.Expense != 20000 || initialPlan.Balance != -20000 {
		t.Fatalf("initial plan: %+v", initialPlan)
	}
	code, data = c.call("GET", "/api/v1/analysis/expenses?from=2026-01&to=2026-03", "", "", "")
	report := decodeResponse[service.ExpenseReport](t, code, 200, data)
	if len(report.Items) != 1 || report.Items[0].Amount != 60000 || report.Items[0].Category.ID != category.Category.ID {
		t.Fatalf("expense report: %+v", report)
	}
	code, data = c.call("GET", "/api/v1/sync/revision", "", "", "")
	if next := decodeResponse[struct {
		Revision string `json:"revision"`
	}](t, code, 200, data); next.Revision == initialSync.Revision {
		t.Fatal("sync did not detect writes")
	}
	occPath := "/api/v1/entries/" + entry.Entry.ID + "/occurrences/2026-12"
	statusPath := "/api/v1/entries/" + entry.Entry.ID + "/status/2026-12"
	code, data = c.call("GET", occPath, "", "", "")
	occ := decodeResponse[service.OccurrenceResource](t, code, 200, data)
	code, _ = c.call("PUT", statusPath, "", occ.Revision, "mark")
	if code != 204 {
		t.Fatalf("mark: %d", code)
	}
	code, _ = c.call("PUT", statusPath, "", occ.Revision, "mark")
	if code != 204 {
		t.Fatalf("mark replay: %d", code)
	}
	code, _ = c.call("PUT", statusPath, "", occ.Revision, "stale-mark")
	if code != 409 {
		t.Fatalf("stale mark: %d", code)
	}
	code, data = c.call("GET", "/api/v1/entries?month=2026-12", "", "", "")
	page := decodeResponse[service.EntryPage](t, code, 200, data)
	if len(page.Items) != 1 || len(page.Items[0].MarkedMonths) != 1 {
		t.Fatalf("mark not reflected: %+v", page.Items)
	}
	code, data = c.call("GET", occPath, "", "", "")
	occ = decodeResponse[service.OccurrenceResource](t, code, 200, data)
	code, _ = c.call("DELETE", statusPath, "", occ.Revision, "unmark")
	if code != 204 {
		t.Fatalf("unmark: %d", code)
	}
	code, data = c.call("GET", "/api/v1/entries?month=2026-12", "", "", "")
	page = decodeResponse[service.EntryPage](t, code, 200, data)
	if len(page.Items) != 1 || len(page.Items[0].MarkedMonths) != 0 {
		t.Fatal("unmark not reflected")
	}
	code, data = c.call("GET", occPath, "", "", "")
	occ = decodeResponse[service.OccurrenceResource](t, code, 200, data)
	code, _ = c.call("PUT", statusPath, "", occ.Revision, "remark")
	if code != 204 {
		t.Fatalf("remark: %d", code)
	}
	short := fmt.Sprintf(`{"name":"Aluguel fictício","kind":"expense","amount":20000,"frequency":"monthly","start":"2026-01","end":"2026-06","categoryId":%q}`, category.Category.ID)
	code, data = c.call("PUT", "/api/v1/entries/"+entry.Entry.ID, short, entry.Revision, "shorten")
	entry = decodeResponse[service.EntryResource](t, code, 200, data)
	code, data = c.call("PUT", "/api/v1/entries/"+entry.Entry.ID, body, entry.Revision, "extend")
	entry = decodeResponse[service.EntryResource](t, code, 200, data)
	code, data = c.call("GET", "/api/v1/entries?month=2026-12", "", "", "")
	page = decodeResponse[service.EntryPage](t, code, 200, data)
	if len(page.Items) != 1 || len(page.Items[0].MarkedMonths) != 0 {
		t.Fatalf("invalid mark returned: %+v", page.Items)
	}
	code, data = c.call("GET", occPath, "", "", "")
	occ = decodeResponse[service.OccurrenceResource](t, code, 200, data)
	code, _ = c.call("DELETE", occPath, "", occ.Revision, "exclude")
	if code != 204 {
		t.Fatalf("exclude: %d", code)
	}
	code, data = c.call("GET", "/api/v1/planning/2026-12", "", "", "")
	plan := decodeResponse[service.Planning](t, code, 200, data)
	if plan.Expense != 0 {
		t.Fatalf("excluded occurrence included: %+v", plan)
	}
	code, data = c.call("GET", "/api/v1/periods/2026-12", "", "", "")
	period := decodeResponse[service.PeriodResponse](t, code, 200, data)
	periodBody := `{"from":"2026-12-02","to":"2026-12-31"}`
	code, _ = c.call("PUT", "/api/v1/periods/2026-12", periodBody, period.Revision, "entry-create")
	if code != 409 {
		t.Fatalf("idempotency key reused across resource types: %d", code)
	}
	code, data = c.call("PUT", "/api/v1/periods/2026-12", periodBody, period.Revision, "period")
	periodUpdated := decodeResponse[service.PeriodResponse](t, code, 200, data)
	code, _ = c.call("PUT", "/api/v1/periods/2026-12", periodBody, period.Revision, "period")
	if code != 200 {
		t.Fatalf("period replay: %d", code)
	}
	code, _ = c.call("PUT", "/api/v1/periods/2026-12", periodBody, period.Revision, "stale-period")
	if code != 409 {
		t.Fatalf("stale period: %d", code)
	}
	code, _ = c.call("DELETE", "/api/v1/periods/2026-12", "", periodUpdated.Revision, "reset-period")
	if code != 200 {
		t.Fatalf("reset period: %d", code)
	}
	code, data = c.call("GET", "/api/v1/categories?limit=2", "", "", "")
	categories := decodeResponse[service.CategoryPage](t, code, 200, data)
	if categories.NextCursor == nil {
		t.Fatal("expected category cursor")
	}
	code, _ = c.call("GET", "/api/v1/categories?limit=2&cursor="+url.QueryEscape(*categories.NextCursor), "", "", "")
	if code != 200 {
		t.Fatalf("category continuation: %d", code)
	}
	code, _ = c.call("DELETE", "/api/v1/categories/"+category.Category.ID, "", category.Revision, "archive")
	if code != 204 {
		t.Fatalf("archive: %d", code)
	}
	code, _ = c.call("GET", "/api/v1/categories?limit=2&cursor="+url.QueryEscape(*categories.NextCursor), "", "", "")
	if code != 409 {
		t.Fatalf("changed page should conflict: %d", code)
	}
	code, _ = c.call("POST", "/api/v1/entries", body, write.Revision, "archived-category")
	if code != 409 {
		t.Fatalf("new assignment to archived category: %d", code)
	}
	code, data = c.call("PUT", "/api/v1/entries/"+entry.Entry.ID, body, entry.Revision, "retain-archived")
	entry = decodeResponse[service.EntryResource](t, code, 200, data)
	code, data = c.call("GET", "/api/v1/export", "", "", "")
	exported := decodeResponse[struct {
		Version    int               `json:"version"`
		Entries    []domain.Entry    `json:"entries"`
		Categories []domain.Category `json:"categories"`
	}](t, code, 200, data)
	if exported.Version != 1 || len(exported.Entries) != 1 || len(exported.Entries[0].ExcludedMonths) != 1 {
		t.Fatalf("export: %+v", exported)
	}
	code, _ = c.call("DELETE", "/api/v1/entries/"+entry.Entry.ID, "", entry.Revision, "delete-entry")
	if code != 204 {
		t.Fatalf("delete entry: %d", code)
	}
	code, _ = c.call("DELETE", "/api/v1/entries/"+entry.Entry.ID, "", entry.Revision, "delete-entry")
	if code != 204 {
		t.Fatalf("delete replay: %d", code)
	}
	code, data = c.call("GET", "/api/v1/export", "", "", "")
	exported = decodeResponse[struct {
		Version    int               `json:"version"`
		Entries    []domain.Entry    `json:"entries"`
		Categories []domain.Category `json:"categories"`
	}](t, code, 200, data)
	if len(exported.Entries) != 0 {
		t.Fatal("deleted entry remained in export")
	}
}

func TestLocalSessionExpiryAndCORS(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	server, err := newWithClock("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret, "http://127.0.0.1:5173", clock)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler)
	defer httpServer.Close()
	c := &localClient{t: t, base: httpServer.URL, client: httpServer.Client()}
	code, data := c.call("POST", "/_dev/session", "", "", "")
	session := decodeResponse[struct {
		DeviceSession string `json:"deviceSession"`
	}](t, code, 200, data)
	c.session = session.DeviceSession
	mu.Lock()
	now = now.Add(19 * time.Minute)
	mu.Unlock()
	code, _ = c.call("GET", "/api/v1/sync/revision", "", "", "")
	if code != 200 {
		t.Fatal(code)
	}
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	code, _ = c.call("GET", "/api/v1/sync/revision", "", "", "")
	if code != 401 {
		t.Fatalf("polling extended session: %d", code)
	}
	code, _ = c.call("POST", "/api/v1/session/activity", "", "", "")
	if code != 401 {
		t.Fatalf("expired activity was accepted: %d", code)
	}
	code, data = c.call("POST", "/_dev/session", "", "", "")
	session = decodeResponse[struct {
		DeviceSession string `json:"deviceSession"`
	}](t, code, 200, data)
	c.session = session.DeviceSession
	mu.Lock()
	now = now.Add(19 * time.Minute)
	mu.Unlock()
	code, _ = c.call("POST", "/api/v1/session/activity", "", "", "")
	if code != 204 {
		t.Fatalf("active interaction rejected: %d", code)
	}
	mu.Lock()
	now = now.Add(19 * time.Minute)
	mu.Unlock()
	code, _ = c.call("GET", "/api/v1/sync/revision", "", "", "")
	if code != 200 {
		t.Fatalf("activity did not renew session: %d", code)
	}
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	code, _ = c.call("GET", "/api/v1/sync/revision", "", "", "")
	if code != 401 {
		t.Fatalf("renewed session did not expire: %d", code)
	}
	for _, tc := range []struct {
		origin string
		status int
		allow  string
	}{
		{"http://127.0.0.1:5173", 204, "http://127.0.0.1:5173"},
		{"http://example.com", 403, ""},
	} {
		req, _ := http.NewRequest("OPTIONS", httpServer.URL+"/api/v1/entries", nil)
		req.Header.Set("Origin", tc.origin)
		response, err := httpServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != tc.status || response.Header.Get("Access-Control-Allow-Origin") != tc.allow {
			t.Fatalf("CORS origin %s: %d", tc.origin, response.StatusCode)
		}
	}
	if _, err = NewWithOrigin("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret, "https://example.com"); err == nil {
		t.Fatal("non-loopback origin accepted")
	}
}

func TestLocalConcurrentEditsRejectStaleRevision(t *testing.T) {
	server, err := New("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler)
	defer httpServer.Close()
	c := &localClient{t: t, base: httpServer.URL, client: httpServer.Client()}
	code, data := c.call("POST", "/_dev/session", "", "", "")
	session := decodeResponse[struct {
		DeviceSession string `json:"deviceSession"`
	}](t, code, 200, data)
	c.session = session.DeviceSession
	code, data = c.call("GET", "/api/v1/write-context", "", "", "")
	write := decodeResponse[service.WriteContext](t, code, 200, data)
	body := `{"name":"Renda fictícia","kind":"income","amount":1000,"frequency":"monthly","start":"2026-01"}`
	code, data = c.call("POST", "/api/v1/entries", body, write.Revision, "create-concurrent")
	entry := decodeResponse[service.EntryResource](t, code, 201, data)
	start := make(chan struct{})
	type result struct {
		status int
		err    error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func(index int) {
			<-start
			req, err := http.NewRequest("PUT", c.base+"/api/v1/entries/"+entry.Entry.ID, strings.NewReader(body))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+testSecret)
			req.Header.Set("X-Device-Session", c.session)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Expected-Revision", entry.Revision)
			req.Header.Set("Idempotency-Key", fmt.Sprintf("concurrent-%d", index))
			response, err := c.client.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			response.Body.Close()
			results <- result{status: response.StatusCode}
		}(i)
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil {
		t.Fatalf("concurrent request failed: %v %v", a.err, b.err)
	}
	if !(a.status == 200 && b.status == 409 || a.status == 409 && b.status == 200) {
		t.Fatalf("concurrent updates: %d %d", a.status, b.status)
	}
}

func TestLocalSingleIncomeMarkAndExport(t *testing.T) {
	server, err := New("development", "127.0.0.1:0", "INSECURE_SYNTHETIC_ONLY", testSecret)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler)
	defer httpServer.Close()
	c := &localClient{t: t, base: httpServer.URL, client: httpServer.Client()}
	code, data := c.call("POST", "/_dev/session", "", "", "")
	issued := decodeResponse[struct {
		DeviceSession string `json:"deviceSession"`
	}](t, code, 200, data)
	c.session = issued.DeviceSession
	code, data = c.call("GET", "/api/v1/write-context", "", "", "")
	contextValue := decodeResponse[service.WriteContext](t, code, 200, data)
	body := `{"name":"Salário fictício","kind":"income","amount":50000,"frequency":"once","start":"2026-12"}`
	code, data = c.call("POST", "/api/v1/entries", body, contextValue.Revision, "income-create")
	entry := decodeResponse[service.EntryResource](t, code, 201, data)
	occPath := "/api/v1/entries/" + entry.Entry.ID + "/occurrences/2026-12"
	code, data = c.call("GET", occPath, "", "", "")
	occ := decodeResponse[service.OccurrenceResource](t, code, 200, data)
	code, _ = c.call("DELETE", occPath, "", occ.Revision, "exclude-single")
	if code != 400 {
		t.Fatalf("single occurrence deletion accepted: %d", code)
	}
	code, _ = c.call("PUT", "/api/v1/entries/"+entry.Entry.ID+"/status/2026-12", "", occ.Revision, "receive")
	if code != 204 {
		t.Fatalf("mark income: %d", code)
	}
	code, data = c.call("GET", "/api/v1/planning/2026-12", "", "", "")
	plan := decodeResponse[service.Planning](t, code, 200, data)
	if plan.Income != 50000 || plan.Balance != 50000 {
		t.Fatalf("marked income changed totals: %+v", plan)
	}
	code, data = c.call("GET", "/api/v1/export", "", "", "")
	exported := decodeResponse[struct {
		Entries []domain.Entry `json:"entries"`
	}](t, code, 200, data)
	if len(exported.Entries) != 1 || len(exported.Entries[0].ReceivedMonths) != 1 || exported.Entries[0].ReceivedMonths[0] != "2026-12" {
		t.Fatalf("income mark not exported: %+v", exported.Entries)
	}
}
