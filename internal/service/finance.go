// Package service composes financial rules independently of HTTP and storage.
package service

import (
	"context"
	"errors"
	"sort"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"rui/internal/domain"
	"rui/internal/exportv1"
	"rui/internal/identity"
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrConflict     = errors.New("data changed during read")
)

type View struct {
	Revision   string
	Entries    []domain.Entry
	Categories []domain.Category
	Periods    map[domain.Month]domain.Period
}

type Reader interface {
	ReadView(context.Context, identity.Principal) (View, error)
}

type RevisionReader interface {
	ReadRevision(context.Context, identity.Principal) (string, error)
}

// Revision does not record activity. Authorization must already have checked
// the session, and only a separate explicit interaction may renew it.
func (s *Finance) Revision(ctx context.Context, p identity.Principal) (string, error) {
	if !p.Valid() {
		return "", ErrUnauthorized
	}
	var revision string
	var err error
	if reader, ok := s.reader.(RevisionReader); ok {
		revision, err = reader.ReadRevision(ctx, p)
	} else {
		var view View
		view, err = s.reader.ReadView(ctx, p)
		revision = view.Revision
	}
	if err != nil {
		return "", err
	}
	if revision == "" {
		return "", errors.New("missing view revision")
	}
	return revision, nil
}

type Finance struct {
	reader             Reader
	cursorKey          []byte
	previousCursorKeys [][]byte
}

func NewFinance(reader Reader, cursorKey []byte, previousKeys ...[]byte) (*Finance, error) {
	if reader == nil || len(cursorKey) < 32 {
		return nil, errors.New("reader and cursor key of at least 32 bytes required")
	}
	keys, err := copyPreviousKeys(previousKeys)
	if err != nil {
		return nil, err
	}
	return &Finance{reader: reader, cursorKey: append([]byte(nil), cursorKey...), previousCursorKeys: keys}, nil
}

type Planning struct {
	Revision string         `json:"revision"`
	Month    domain.Month   `json:"month"`
	Period   domain.Period  `json:"period"`
	Income   int64          `json:"income"`
	Expense  int64          `json:"expense"`
	Balance  int64          `json:"balance"`
	Blocks   []domain.Block `json:"blocks"`
}

func (s *Finance) Planning(ctx context.Context, p identity.Principal, month domain.Month) (Planning, error) {
	if !p.Valid() {
		return Planning{}, ErrUnauthorized
	}
	if !month.Valid() {
		return Planning{}, domain.ErrInvalid
	}
	view, err := s.reader.ReadView(ctx, p)
	if err != nil {
		return Planning{}, err
	}
	if view.Revision == "" {
		return Planning{}, errors.New("missing view revision")
	}
	totals, err := domain.Calculate(view.Entries, month)
	if err != nil {
		return Planning{}, err
	}
	period, ok := view.Periods[month]
	if !ok {
		period, err = domain.MonthPeriod(month)
		if err != nil {
			return Planning{}, err
		}
	}
	blocks, err := domain.Blocks(period, totals.Balance)
	if err != nil {
		return Planning{}, err
	}
	return Planning{view.Revision, month, period, totals.Income, totals.Expense, totals.Balance, blocks}, nil
}

type ExpenseItem struct {
	Category domain.Category `json:"category"`
	Amount   int64           `json:"amount"`
}
type ExpenseReport struct {
	Revision string        `json:"revision"`
	Items    []ExpenseItem `json:"items"`
}

func (s *Finance) Expenses(ctx context.Context, p identity.Principal, from, to domain.Month) (ExpenseReport, error) {
	if !p.Valid() {
		return ExpenseReport{}, ErrUnauthorized
	}
	if !from.Valid() || !to.Valid() || from > to {
		return ExpenseReport{}, domain.ErrInvalid
	}
	view, err := s.reader.ReadView(ctx, p)
	if err != nil {
		return ExpenseReport{}, err
	}
	if view.Revision == "" {
		return ExpenseReport{}, errors.New("missing view revision")
	}
	totals, err := domain.Expenses(view.Entries, from, to)
	if err != nil {
		return ExpenseReport{}, err
	}
	categories := make(map[string]domain.Category, len(view.Categories))
	for _, c := range view.Categories {
		categories[c.ID] = c
	}
	items := make([]ExpenseItem, 0, len(totals))
	for _, total := range totals {
		c, ok := categories[total.CategoryID]
		if !ok {
			if total.CategoryID != "other-expense" {
				return ExpenseReport{}, errors.New("missing category")
			}
			c, _ = domain.Other("expense")
		}
		if c.Kind != "expense" {
			return ExpenseReport{}, errors.New("invalid category kind")
		}
		items = append(items, ExpenseItem{Category: c, Amount: total.Amount})
	}
	collator := collate.New(language.BrazilianPortuguese)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Amount != items[j].Amount {
			return items[i].Amount > items[j].Amount
		}
		if c := collator.CompareString(items[i].Category.Name, items[j].Category.Name); c != 0 {
			return c < 0
		}
		return items[i].Category.ID < items[j].Category.ID
	})
	return ExpenseReport{Revision: view.Revision, Items: items}, nil
}

func (s *Finance) Export(ctx context.Context, p identity.Principal) ([]byte, error) {
	if !p.Valid() {
		return nil, ErrUnauthorized
	}
	view, err := s.reader.ReadView(ctx, p)
	if err != nil {
		return nil, err
	}
	if view.Revision == "" {
		return nil, errors.New("missing view revision")
	}
	return exportv1.Marshal(exportv1.Snapshot{Entries: view.Entries, Categories: view.Categories, Periods: view.Periods})
}
