package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"rui/internal/domain"
	"rui/internal/identity"
)

type testReader struct {
	view View
	err  error
	got  identity.Principal
}

func (r *testReader) ReadView(_ context.Context, p identity.Principal) (View, error) {
	r.got = p
	return r.view, r.err
}

func TestPlanningAndExpenseReportUseSameDomainRules(t *testing.T) {
	r := &testReader{view: View{Revision: "r1", Categories: domain.Defaults(), Periods: map[domain.Month]domain.Period{"2026-12": {From: "2026-12-28", To: "2027-01-05"}}, Entries: []domain.Entry{
		{ID: "salary", Name: "Salário", Kind: "income", Amount: 500001, Frequency: "monthly", Start: "2026-01", CategoryID: "salary", ReceivedMonths: []domain.Month{"2026-12"}},
		{ID: "rent", Name: "Aluguel", Kind: "expense", Amount: 150000, Frequency: "monthly", Start: "2026-01", CategoryID: "home", PaidMonths: []domain.Month{"2026-12"}},
		{ID: "doctor", Name: "Médico", Kind: "expense", Amount: 50000, Frequency: "monthly", Start: "2026-01", CategoryID: "health", ExcludedMonths: []domain.Month{"2026-12"}},
	}}}
	r.view.Categories[6].Archived = true
	s, _ := NewFinance(r, []byte("0123456789abcdef0123456789abcdef"))
	p := identity.Principal{Issuer: "issuer", Subject: "one"}
	plan, err := s.Planning(context.Background(), p, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Income != 500001 || plan.Expense != 150000 || plan.Balance != 350001 || len(plan.Blocks) != 2 || plan.Blocks[0].Amount != 175001 || plan.Blocks[1].Amount != 175000 || r.got != p {
		t.Fatalf("%+v", plan)
	}
	report, err := s.Expenses(context.Background(), p, "2026-11", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 2 || report.Items[0].Amount != 300000 || !report.Items[0].Category.Archived || report.Items[1].Amount != 50000 {
		t.Fatalf("%+v", report)
	}
	data, err := s.Export(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Version int            `json:"version"`
		Entries []domain.Entry `json:"entries"`
	}
	if err = json.Unmarshal(data, &out); err != nil || out.Version != 1 || len(out.Entries) != 3 {
		t.Fatal(err)
	}
}

func TestFinanceRejectsInvalidInputAndPropagatesFailures(t *testing.T) {
	r := &testReader{view: View{Revision: "r"}}
	s, _ := NewFinance(r, []byte("0123456789abcdef0123456789abcdef"))
	p := identity.Principal{Issuer: "i", Subject: "s"}
	if _, err := s.Planning(context.Background(), p, "2026-13"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Expenses(context.Background(), p, "2026-12", "2026-11"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Export(context.Background(), identity.Principal{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	r.err = ErrConflict
	if _, err := s.Export(context.Background(), p); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
