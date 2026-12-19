//go:build integration

package dynamoreader

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/api"
	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type syntheticAuthenticator struct{ p identity.Principal }

func (a syntheticAuthenticator) Authenticate(context.Context, *http.Request) (identity.Principal, error) {
	return a.p, nil
}

func partitionItems(ctx context.Context, client *dynamodb.Client, table, pk string) (*dynamodb.QueryOutput, error) {
	return client.Query(ctx, &dynamodb.QueryInput{
		TableName: aws.String(table), KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": &types.AttributeValueMemberS{Value: pk}},
		ConsistentRead:            aws.Bool(true), Limit: aws.Int32(100),
	})
}

// This exercises the real adapter and the HTTP handlers in-process. The
// authenticator is synthetic: it does not establish application security.
func TestIntegrationReadHandlers(t *testing.T) {
	client := integrationClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	p := identity.Principal{Issuer: "rui-integration-test", Subject: hex.EncodeToString(nonce[:])}
	encoded, _ := json.Marshal([]string{p.Issuer, p.Subject})
	digest := sha256.Sum256(encoded)
	pk := "USER#" + hex.EncodeToString(digest[:])
	t.Logf("synthetic partition for cleanup: %s", pk)
	for _, table := range []string{testDataTable, testIdentityTable} {
		out, err := partitionItems(ctx, client, table, pk)
		if err != nil || len(out.Items) != 0 || len(out.LastEvaluatedKey) != 0 {
			t.Fatalf("synthetic partition must be empty before use: %v", err)
		}
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 60*time.Second)
		defer stop()
		for _, table := range []string{testDataTable, testIdentityTable} {
			// The partition was verified empty before the test and belongs only to this fixture.
			for batch := 0; batch < 20; batch++ {
				out, err := partitionItems(cleanupCtx, client, table, pk)
				if err != nil {
					t.Errorf("read synthetic records for cleanup: %v", err)
					break
				}
				if len(out.Items) == 0 {
					break
				}
				for _, item := range out.Items {
					if _, err := client.DeleteItem(cleanupCtx, &dynamodb.DeleteItemInput{TableName: aws.String(table), Key: map[string]types.AttributeValue{"pk": item["pk"], "sk": item["sk"]}}); err != nil {
						t.Errorf("delete synthetic record: %v", err)
						return
					}
				}
			}
			out, err := partitionItems(cleanupCtx, client, table, pk)
			if err != nil || len(out.Items) != 0 || len(out.LastEvaluatedKey) != 0 {
				t.Errorf("synthetic records may remain in %s: %v", table, err)
			}
		}
	})
	repo, err := dynamo.New(client, testDataTable, testIdentityTable)
	if err != nil {
		t.Fatal(err)
	}
	epochItem, err := client.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(testIdentityTable), Key: key("SYSTEM", "RESTORE_EPOCH"), ConsistentRead: aws.Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	epoch := epochItem.Item["epoch"].(*types.AttributeValueMemberS).Value
	if err = repo.InitializeAccount(ctx, p, epoch, "initialize"); err != nil {
		t.Fatal(err)
	}
	entries := []domain.Entry{
		{ID: "income", Name: "Renda fictícia", Kind: "income", Amount: 100000, Frequency: "monthly", Start: "2026-01"},
		{ID: "expense", Name: "Gasto fictício", Kind: "expense", Amount: 20000, Frequency: "monthly", Start: "2026-01"},
	}
	for _, e := range entries {
		if _, err = repo.SaveEntry(ctx, p, epoch, nil, e, "create-"+e.ID); err != nil {
			t.Fatal(err)
		}
	}
	occurrence, err := repo.GetOccurrence(ctx, p, "expense", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ChangeOccurrence(ctx, p, occurrence, dynamo.Mark, "mark"); err != nil {
		t.Fatal(err)
	}
	reader, err := New(repo, 100, 2000)
	if err != nil {
		t.Fatal(err)
	}
	finance, err := service.NewFinance(reader, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	periodStore, err := NewPeriodStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	periods, err := service.NewPeriods(periodStore, []byte("abcdef0123456789abcdef0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	commandStore, err := NewCommandStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	commands, err := service.NewCommands(commandStore, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := api.NewHandlerWithCommands(syntheticAuthenticator{p}, finance, periods, commands)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	w := get("/api/v1/planning/2026-12")
	var planning service.Planning
	if err = json.Unmarshal(w.Body.Bytes(), &planning); w.Code != 200 || err != nil || planning.Income != 100000 || planning.Expense != 20000 || planning.Balance != 80000 {
		t.Fatalf("planning: status %d, body %s, error %v", w.Code, w.Body.String(), err)
	}
	w = get("/api/v1/sync/revision")
	var syncRevision struct {
		Revision string `json:"revision"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &syncRevision); w.Code != 200 || err != nil || syncRevision.Revision != planning.Revision {
		t.Fatalf("sync revision differs from snapshot: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = get("/api/v1/entries?month=2026-12&limit=1")
	var page service.EntryPage
	if err = json.Unmarshal(w.Body.Bytes(), &page); w.Code != 200 || err != nil || len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatalf("first page: status %d, body %s, error %v", w.Code, w.Body.String(), err)
	}
	w = get("/api/v1/periods/2026-12")
	var initial service.PeriodResponse
	if err = json.Unmarshal(w.Body.Bytes(), &initial); w.Code != 200 || err != nil || !initial.IsDefault || initial.Revision == "" {
		t.Fatalf("initial period: %d %s %v", w.Code, w.Body.String(), err)
	}
	putPeriod := func(op string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/periods/2026-12", strings.NewReader(`{"from":"2026-12-02","to":"2026-12-31"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Expected-Revision", initial.Revision)
		req.Header.Set("Idempotency-Key", op)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}
	w = putPeriod("change-period")
	var updated service.PeriodResponse
	if err = json.Unmarshal(w.Body.Bytes(), &updated); w.Code != 200 || err != nil || updated.IsDefault || updated.Revision == initial.Revision {
		t.Fatalf("period update: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = get("/api/v1/sync/revision")
	if err = json.Unmarshal(w.Body.Bytes(), &syncRevision); w.Code != 200 || err != nil || syncRevision.Revision == planning.Revision {
		t.Fatalf("sync did not detect change: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = putPeriod("change-period")
	if w.Code != 200 {
		t.Fatalf("period idempotency: %d %s", w.Code, w.Body.String())
	}
	w = putPeriod("conflicting-period")
	if w.Code != 409 {
		t.Fatalf("period conflict: %d %s", w.Code, w.Body.String())
	}
	w = get("/api/v1/entries?month=2026-12&limit=1&cursor=" + url.QueryEscape(*page.NextCursor))
	if w.Code != http.StatusConflict {
		t.Fatalf("changed page: status %d, body %s", w.Code, w.Body.String())
	}
	w = get("/api/v1/export")
	var exported struct {
		Version int            `json:"version"`
		Entries []domain.Entry `json:"entries"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &exported); w.Code != 200 || err != nil || exported.Version != 1 || len(exported.Entries) != 2 {
		t.Fatalf("export: status %d, body %s, error %v", w.Code, w.Body.String(), err)
	}
	marked := false
	for _, entry := range exported.Entries {
		if entry.ID == "expense" && len(entry.PaidMonths) == 1 && entry.PaidMonths[0] == "2026-12" {
			marked = true
		}
	}
	if !marked {
		t.Fatal("export lost the synthetic occurrence mark")
	}
	w = get("/api/v1/analysis/expenses?from=2026-12&to=2026-12")
	var report service.ExpenseReport
	if err = json.Unmarshal(w.Body.Bytes(), &report); w.Code != 200 || err != nil || len(report.Items) != 1 || report.Items[0].Amount != 20000 {
		t.Fatalf("expenses: status %d, body %s, error %v", w.Code, w.Body.String(), err)
	}
	reset := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/periods/2026-12", nil)
		req.Header.Set("X-Expected-Revision", updated.Revision)
		req.Header.Set("Idempotency-Key", "reset-period")
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}
	w = reset()
	var restored service.PeriodResponse
	if err = json.Unmarshal(w.Body.Bytes(), &restored); w.Code != 200 || err != nil || !restored.IsDefault || restored.Revision == initial.Revision {
		t.Fatalf("period reset: %d %s %v", w.Code, w.Body.String(), err)
	}
	if w = reset(); w.Code != 200 {
		t.Fatalf("idempotent period reset: %d %s", w.Code, w.Body.String())
	}
	// Exercise HTTP writes against the real repository using only this
	// synthetic partition. Replays retain the original encrypted revision.
	w = get("/api/v1/write-context")
	var writeContext service.WriteContext
	if err = json.Unmarshal(w.Body.Bytes(), &writeContext); w.Code != 200 || err != nil || writeContext.Revision == "" {
		t.Fatalf("write context: %d %s %v", w.Code, w.Body.String(), err)
	}
	mutate := func(method, path, body, revision, op string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Expected-Revision", revision)
		req.Header.Set("Idempotency-Key", op)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}
	categoryBody := `{"name":"Categoria fictícia","kind":"expense","icon":"house","color":"#5489b8"}`
	w = mutate("POST", "/api/v1/categories", categoryBody, writeContext.Revision, "http-category")
	var category service.CategoryResource
	if err = json.Unmarshal(w.Body.Bytes(), &category); w.Code != 201 || err != nil || category.Revision == "" {
		t.Fatalf("category create: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = mutate("POST", "/api/v1/categories", categoryBody, writeContext.Revision, "http-category")
	var replayCategory service.CategoryResource
	if err = json.Unmarshal(w.Body.Bytes(), &replayCategory); w.Code != 201 || err != nil || category.Category.ID != replayCategory.Category.ID {
		t.Fatalf("category replay: %d %s %v", w.Code, w.Body.String(), err)
	}
	categoryEditBody := `{"name":"Categoria editada","kind":"expense","icon":"house","color":"#5489b8"}`
	w = mutate("PUT", "/api/v1/categories/"+category.Category.ID, categoryEditBody, category.Revision, "http-category-edit")
	if err = json.Unmarshal(w.Body.Bytes(), &category); w.Code != 200 || err != nil || category.Category.Name != "Categoria editada" {
		t.Fatalf("category edit: %d %s %v", w.Code, w.Body.String(), err)
	}
	entryBody, _ := json.Marshal(map[string]any{"name": "Série fictícia", "kind": "expense", "amount": 12345, "frequency": "monthly", "start": "2026-01", "categoryId": category.Category.ID})
	w = mutate("POST", "/api/v1/entries", string(entryBody), writeContext.Revision, "http-entry")
	var entry service.EntryResource
	if err = json.Unmarshal(w.Body.Bytes(), &entry); w.Code != 201 || err != nil || entry.Revision == "" {
		t.Fatalf("entry create: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = mutate("POST", "/api/v1/entries", string(entryBody), writeContext.Revision, "http-entry")
	var replayEntry service.EntryResource
	if err = json.Unmarshal(w.Body.Bytes(), &replayEntry); w.Code != 201 || err != nil || entry.Entry.ID != replayEntry.Entry.ID {
		t.Fatalf("entry replay: %d %s %v", w.Code, w.Body.String(), err)
	}
	changedBody, _ := json.Marshal(map[string]any{"name": "Conteúdo diferente", "kind": "expense", "amount": 12345, "frequency": "monthly", "start": "2026-01", "categoryId": category.Category.ID})
	if w = mutate("POST", "/api/v1/entries", string(changedBody), writeContext.Revision, "http-entry"); w.Code != 409 {
		t.Fatalf("idempotency key reused with different body: %d %s", w.Code, w.Body.String())
	}
	raceOccPath := "/api/v1/entries/" + entry.Entry.ID + "/occurrences/2027-01"
	raceStatusPath := "/api/v1/entries/" + entry.Entry.ID + "/status/2027-01"
	w = get(raceOccPath)
	var raceVersion service.OccurrenceResource
	if err = json.Unmarshal(w.Body.Bytes(), &raceVersion); w.Code != 200 || err != nil {
		t.Fatalf("race revision: %d %s %v", w.Code, w.Body.String(), err)
	}
	type raceResult struct {
		op     string
		status int
	}
	start := make(chan struct{})
	results := make(chan raceResult, 2)
	for _, op := range []string{"http-race-a", "http-race-b"} {
		go func(operation string) {
			<-start
			response := mutate("PUT", raceStatusPath, "", raceVersion.Revision, operation)
			results <- raceResult{operation, response.Code}
		}(op)
	}
	close(start)
	one, two := <-results, <-results
	for _, result := range []*raceResult{&one, &two} {
		if result.status == 503 {
			result.status = mutate("PUT", raceStatusPath, "", raceVersion.Revision, result.op).Code
		}
	}
	if !(one.status == 204 && two.status == 409 || one.status == 409 && two.status == 204) {
		t.Fatalf("concurrent occurrence writes: %d %d", one.status, two.status)
	}
	occPath := "/api/v1/entries/" + entry.Entry.ID + "/occurrences/2026-12"
	statusPath := "/api/v1/entries/" + entry.Entry.ID + "/status/2026-12"
	w = get(occPath)
	var occ service.OccurrenceResource
	if err = json.Unmarshal(w.Body.Bytes(), &occ); w.Code != 200 || err != nil || occ.Revision == "" {
		t.Fatalf("occurrence read: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = mutate("PUT", statusPath, "", occ.Revision, "http-mark")
	if w.Code != 204 {
		t.Fatalf("mark: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("PUT", statusPath, "", occ.Revision, "http-mark"); w.Code != 204 {
		t.Fatalf("mark replay: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("PUT", statusPath, "", occ.Revision, "http-mark-stale"); w.Code != 409 {
		t.Fatalf("stale occurrence: %d %s", w.Code, w.Body.String())
	}
	w = get(occPath)
	if err = json.Unmarshal(w.Body.Bytes(), &occ); w.Code != 200 || err != nil {
		t.Fatal("read marked occurrence")
	}
	if w = mutate("DELETE", statusPath, "", occ.Revision, "http-unmark"); w.Code != 204 {
		t.Fatalf("unmark: %d %s", w.Code, w.Body.String())
	}
	w = get(occPath)
	if err = json.Unmarshal(w.Body.Bytes(), &occ); w.Code != 200 || err != nil {
		t.Fatal("read unmarked occurrence")
	}
	if w = mutate("PUT", statusPath, "", occ.Revision, "http-remark"); w.Code != 204 {
		t.Fatalf("remark: %d %s", w.Code, w.Body.String())
	}
	shortBody, _ := json.Marshal(map[string]any{"name": "Série fictícia", "kind": "expense", "amount": 12345, "frequency": "monthly", "start": "2026-01", "end": "2026-06", "categoryId": category.Category.ID})
	w = mutate("PUT", "/api/v1/entries/"+entry.Entry.ID, string(shortBody), entry.Revision, "http-shorten")
	if err = json.Unmarshal(w.Body.Bytes(), &entry); w.Code != 200 || err != nil {
		t.Fatalf("shorten: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = mutate("PUT", "/api/v1/entries/"+entry.Entry.ID, string(entryBody), entry.Revision, "http-extend")
	if err = json.Unmarshal(w.Body.Bytes(), &entry); w.Code != 200 || err != nil {
		t.Fatalf("extend: %d %s %v", w.Code, w.Body.String(), err)
	}
	w = get("/api/v1/entries?month=2026-12&limit=100")
	var afterEdit service.EntryPage
	if err = json.Unmarshal(w.Body.Bytes(), &afterEdit); w.Code != 200 || err != nil {
		t.Fatalf("list after edit: %d %s %v", w.Code, w.Body.String(), err)
	}
	seen := false
	for _, item := range afterEdit.Items {
		if item.ID == entry.Entry.ID {
			seen = true
			if len(item.MarkedMonths) != 0 {
				t.Fatal("invalidated mark returned after extending series")
			}
		}
	}
	if !seen {
		t.Fatal("extended series missing from list")
	}
	w = get(occPath)
	if err = json.Unmarshal(w.Body.Bytes(), &occ); w.Code != 200 || err != nil {
		t.Fatal("read remarked occurrence")
	}
	if w = mutate("DELETE", occPath, "", occ.Revision, "http-exclude"); w.Code != 204 {
		t.Fatalf("exclude: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("DELETE", "/api/v1/categories/"+category.Category.ID, "", category.Revision, "http-archive"); w.Code != 204 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("POST", "/api/v1/entries", string(entryBody), writeContext.Revision, "http-disallowed"); w.Code != 409 {
		t.Fatalf("archived association: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("PUT", "/api/v1/entries/"+entry.Entry.ID, string(entryBody), entry.Revision, "http-edit"); w.Code != 200 {
		t.Fatalf("edit series: %d %s", w.Code, w.Body.String())
	}
	if err = json.Unmarshal(w.Body.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if w = mutate("DELETE", "/api/v1/entries/"+entry.Entry.ID, "", entry.Revision, "http-delete"); w.Code != 204 {
		t.Fatalf("delete series: %d %s", w.Code, w.Body.String())
	}
	if w = mutate("DELETE", "/api/v1/entries/"+entry.Entry.ID, "", entry.Revision, "http-delete"); w.Code != 204 {
		t.Fatalf("delete replay: %d %s", w.Code, w.Body.String())
	}
}
