package dynamo

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
)

func TestExportV1FromConsistentRecordsRejectsMissingRules(t *testing.T) {
	f := &fakeDynamo{items: map[string]map[string]types.AttributeValue{}}
	p := Principal{Issuer: "issuer", Subject: "alice"}
	f.seed(p, true)
	r, _ := New(f, "data", "identity")
	ctx := context.Background()
	e := domain.Entry{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 100, Frequency: "monthly", Start: "2026-01"}
	created, err := r.SaveEntry(ctx, p, "epoch-1", nil, e, "create")
	if err != nil {
		t.Fatal(err)
	}
	occ, err := r.GetOccurrence(ctx, p, e.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.ChangeOccurrence(ctx, p, occ, Mark, "mark"); err != nil {
		t.Fatal(err)
	}
	e.End = "2026-06"
	short, err := r.SaveEntry(ctx, p, "epoch-1", &created, e, "short")
	if err != nil {
		t.Fatal(err)
	}
	e.End = "2026-12"
	if _, err = r.SaveEntry(ctx, p, "epoch-1", &short, e, "extend"); err != nil {
		t.Fatal(err)
	}
	snap, err := r.ReadSnapshot(ctx, p, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	data, err := ExportV1(snap)
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Version    int               `json:"version"`
		Entries    []domain.Entry    `json:"entries"`
		Categories []domain.Category `json:"categories"`
	}
	if err = json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.Version != 1 || len(exported.Entries) != 1 || exported.Entries[0].Marked("2026-12") || exported.Categories == nil {
		t.Fatal(string(data))
	}
	pk, _ := principalKey(p)
	delete(f.items, id("data", key(pk, ruleKey(e.ID, 1))))
	snap, err = r.ReadSnapshot(ctx, p, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ExportV1(snap); !errors.Is(err, domain.ErrIncompleteRules) {
		t.Fatalf("missing history: %v", err)
	}
}
