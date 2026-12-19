package exportv1

import (
	"encoding/json"
	"errors"
	"testing"

	"rui/internal/domain"
)

func TestMarshalV1IncludesEmptyCollections(t *testing.T) {
	data, err := Marshal(Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if v["version"] != float64(1) {
		t.Fatal(v)
	}
	if _, ok := v["entries"].([]any); !ok {
		t.Fatal(v)
	}
	if _, ok := v["categories"].([]any); !ok {
		t.Fatal(v)
	}
	if _, ok := v["periods"].(map[string]any); !ok {
		t.Fatal(v)
	}
}

func TestMarshalV1PreservesArchivedAndMonthlyData(t *testing.T) {
	categories := domain.Defaults()
	categories[6].Archived = true
	entry := domain.Entry{ID: "e", Name: "Aluguel", Kind: "expense", Amount: 150000, Frequency: "monthly", Start: "2026-01", CategoryID: "home", ExcludedMonths: []domain.Month{"2026-02"}, PaidMonths: []domain.Month{"2026-03"}}
	data, err := Marshal(Snapshot{Entries: []domain.Entry{entry}, Categories: categories, Periods: map[domain.Month]domain.Period{"2026-03": {From: "2026-03-05", To: "2026-04-04"}}})
	if err != nil {
		t.Fatal(err)
	}
	var got backup
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Categories[6].Archived || got.Entries[0].PaidMonths[0] != "2026-03" || got.Entries[0].ExcludedMonths[0] != "2026-02" || got.Periods["2026-03"].To != "2026-04-04" {
		t.Fatal(got)
	}
	entry.CategoryID = "salary"
	if _, err = Marshal(Snapshot{Entries: []domain.Entry{entry}, Categories: categories}); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatal(err)
	}
}
