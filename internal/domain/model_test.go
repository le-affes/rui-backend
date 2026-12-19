package domain

import (
	"errors"
	"math"
	"testing"
	"time"
)

func recurring(id string, kind string, amount int64) Entry {
	return Entry{ID: id, Name: id, Kind: kind, Amount: amount, Frequency: "monthly", Start: "2026-11"}
}

func TestEntryNameUsesFrontendWhitespaceRules(t *testing.T) {
	e := recurring("e", "income", 100)
	e.Name = "\ufeff"
	if e.Valid() {
		t.Fatal("JavaScript-trimmed empty name accepted")
	}
	e.Name = "\u0085"
	if !e.Valid() {
		t.Fatal("U+0085 is not trimmed by JavaScript")
	}
}

func TestBlocksConserveCentsForAllDurations(t *testing.T) {
	start := time.Date(2024, 2, 27, 0, 0, 0, 0, time.UTC)
	for days := 1; days <= 366; days++ {
		p := Period{start.Format("2006-01-02"), start.AddDate(0, 0, days-1).Format("2006-01-02")}
		for _, value := range []int64{-12233, 0, 2, 99349, math.MinInt64, math.MaxInt64} {
			blocks, err := Blocks(p, value)
			if err != nil {
				t.Fatal(err)
			}
			if len(blocks) != (days+6)/7 {
				t.Fatalf("days=%d: blocks=%d", days, len(blocks))
			}
			var sum int64
			for i, b := range blocks {
				last := i*7 + 6
				if last >= days {
					last = days - 1
				}
				if b.From != start.AddDate(0, 0, i*7).Format("2006-01-02") || b.To != start.AddDate(0, 0, last).Format("2006-01-02") {
					t.Fatalf("invalid block: %+v", b)
				}
				sum += b.Amount
			}
			if sum != value {
				t.Fatalf("days=%d value=%d sum=%d", days, value, sum)
			}
		}
	}
	for _, p := range []Period{{"2025-02-29", "2025-03-01"}, {"2024-01-01", "2025-01-01"}, {"2026-02-01", "2026-01-31"}} {
		if p.Valid() {
			t.Fatalf("accepted %+v", p)
		}
	}
	if p, _ := MonthPeriod("2024-02"); p.To != "2024-02-29" {
		t.Fatal(p)
	}
	b, _ := Blocks(Period{"2026-01-01", "2026-01-15"}, -5)
	if b[0].Amount != -2 || b[1].Amount != -2 || b[2].Amount != -1 {
		t.Fatal(b)
	}
}

func TestStatusAndExclusionsDoNotChangeOtherMonths(t *testing.T) {
	income := recurring("salary", "income", 500000)
	expense := recurring("water", "expense", 12122)
	before, err := Calculate([]Entry{income, expense}, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	income, err = income.SetMarked("2026-12", true)
	if err != nil {
		t.Fatal(err)
	}
	expense, err = expense.SetMarked("2026-12", true)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Calculate([]Entry{income, expense}, "2026-12")
	if err != nil || before != after || after.Balance != 487878 {
		t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
	}
	expense, err = expense.Exclude("2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if expense.Active("2026-12") || expense.Marked("2026-12") || !expense.Active("2027-01") {
		t.Fatal(expense)
	}
	if _, err = expense.SetMarked("2026-12", true); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestExpensesInclusiveAndIndependentOfStatus(t *testing.T) {
	e := recurring("rent", "expense", 100)
	e.CategoryID = "home"
	e.End = "2027-01"
	e.ExcludedMonths = []Month{"2026-12"}
	e.PaidMonths = []Month{"2026-11"}
	once := Entry{ID: "once", Name: "once", Kind: "expense", Amount: 50, Frequency: "once", Start: "2026-12", CategoryID: "home"}
	report, err := Expenses([]Entry{e, once}, "2026-11", "2027-01")
	if err != nil || len(report) != 1 || report[0].Amount != 250 {
		t.Fatalf("%+v %v", report, err)
	}
	if _, err = Expenses([]Entry{e}, "2027-01", "2026-11"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestEditSeriesPreservesExceptionsAndPrunesMarks(t *testing.T) {
	e := recurring("rent", "expense", 100)
	e.CategoryID = "home"
	e.ExcludedMonths = []Month{"2026-12"}
	e.PaidMonths = []Month{"2026-11", "2027-01", "2027-02"}
	fields := e
	fields.Amount = 200
	fields.End = "2027-01"
	updated, err := SaveEntry([]Entry{e}, Defaults(), fields)
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].Active("2026-12") || !updated[0].Marked("2026-11") || !updated[0].Marked("2027-01") || updated[0].Marked("2027-02") {
		t.Fatal(updated[0])
	}
	// A later expansion must not restore a marking removed by the edit.
	expanded := updated[0]
	expanded.End = "2027-02"
	expandedEntries, err := SaveEntry(updated, Defaults(), expanded)
	if err != nil || !expandedEntries[0].Active("2027-02") || expandedEntries[0].Marked("2027-02") {
		t.Fatalf("expanded: %+v, error: %v", expandedEntries, err)
	}
	archived, _ := ArchiveCategory(Defaults(), "home")
	if _, err = SaveEntry([]Entry{e}, archived, fields); err != nil {
		t.Fatal(err)
	}
	fields.ID = "new"
	if _, err = SaveEntry([]Entry{e}, archived, fields); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
