package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"rui/internal/domain"
	"rui/internal/identity"
)

func TestCursorPaginationBindsUserFilterRevisionAndExpiry(t *testing.T) {
	r := &testReader{view: View{Revision: "r1", Categories: domain.Defaults(), Entries: []domain.Entry{
		{ID: "b", Name: "B", Kind: "expense", Amount: 200, Frequency: "monthly", Start: "2026-01", PaidMonths: []domain.Month{"2026-12"}},
		{ID: "a", Name: "A", Kind: "income", Amount: 100, Frequency: "once", Start: "2026-12"},
		{ID: "c", Name: "C", Kind: "expense", Amount: 300, Frequency: "once", Start: "2026-11"},
	}}}
	s, _ := NewFinance(r, []byte("0123456789abcdef0123456789abcdef"))
	a := identity.Principal{Issuer: "i", Subject: "a"}
	b := identity.Principal{Issuer: "i", Subject: "b"}
	ctx := context.Background()
	first, err := s.Entries(ctx, a, "2026-12", "", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].ID != "a" || first.NextCursor == nil {
		t.Fatalf("%+v %v", first, err)
	}
	token := *first.NextCursor
	rotated, err := NewFinance(r, []byte("abcdef0123456789abcdef0123456789"), []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rotated.Entries(ctx, a, "2026-12", token, 1); err != nil {
		t.Fatalf("rotation rejected previous cursor: %v", err)
	}
	second, err := s.Entries(ctx, a, "2026-12", token, 1)
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != "b" || len(second.Items[0].MarkedMonths) != 1 || second.NextCursor != nil {
		t.Fatalf("%+v %v", second, err)
	}
	for _, attempt := range []struct {
		p     identity.Principal
		month domain.Month
		token string
		limit int
	}{
		{b, "2026-12", token, 1}, {a, "2026-11", token, 1}, {a, "2026-12", token + "x", 1}, {a, "2026-12", token, 2},
	} {
		if _, err = s.Entries(ctx, attempt.p, attempt.month, attempt.token, attempt.limit); !errors.Is(err, domain.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err = s.Categories(ctx, a, token, 1); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	r.view.Revision = "r2"
	if _, err = s.Entries(ctx, a, "2026-12", token, 1); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = s.decodeCursor(token, a, "entries", "2026-12", 1, time.Now().Add(6*time.Minute)); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = NewFinance(r, []byte("short")); err == nil {
		t.Fatal("accepted weak cursor key")
	}
}

func TestCategoryPagesRetainArchivedAndStableOrder(t *testing.T) {
	r := &testReader{view: View{Revision: "r", Categories: domain.Defaults()}}
	r.view.Categories[6].Archived = true
	s, _ := NewFinance(r, []byte("0123456789abcdef0123456789abcdef"))
	p := identity.Principal{Issuer: "i", Subject: "a"}
	page, err := s.Categories(context.Background(), p, "", 100)
	if err != nil || len(page.Items) != 10 || page.NextCursor != nil {
		t.Fatalf("%+v %v", page, err)
	}
	found := false
	for _, c := range page.Items {
		if c.ID == "home" && c.Archived {
			found = true
		}
	}
	if !found {
		t.Fatal("archived category omitted")
	}
}
