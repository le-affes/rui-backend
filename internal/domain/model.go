package domain

import (
	"errors"
	"math"
	"sort"
	"unicode/utf16"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrOverflow = errors.New("amount overflow")
)

type Entry struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Kind           string  `json:"kind"`
	Amount         int64   `json:"amount"`
	Frequency      string  `json:"frequency"`
	Start          Month   `json:"start"`
	End            Month   `json:"end,omitempty"`
	CategoryID     string  `json:"categoryId,omitempty"`
	ExcludedMonths []Month `json:"excludedMonths,omitempty"`
	PaidMonths     []Month `json:"paidMonths,omitempty"`
	ReceivedMonths []Month `json:"receivedMonths,omitempty"`
}

func contains(a []Month, m Month) bool {
	for _, v := range a {
		if v == m {
			return true
		}
	}
	return false
}
func without(a []Month, m Month) []Month {
	var result []Month
	for _, v := range a {
		if v != m {
			result = append(result, v)
		}
	}
	return result
}
func uniqueValid(a []Month) bool {
	seen := make(map[Month]bool)
	for _, m := range a {
		if !m.Valid() || seen[m] {
			return false
		}
		seen[m] = true
	}
	return true
}
func jsLength(s string) int { return len(utf16.Encode([]rune(s))) }

func (e Entry) Valid() bool {
	return e.ID != "" && trimJS(e.Name) != "" && jsLength(e.Name) <= 100 &&
		(e.Kind == "income" || e.Kind == "expense") && (e.Frequency == "once" || e.Frequency == "monthly") &&
		e.Amount > 0 && e.Amount <= 1_000_000_000_000 && e.Start.Valid() &&
		(e.End == "" || e.End.Valid() && e.End >= e.Start) &&
		(len(e.ExcludedMonths) == 0 || e.Frequency == "monthly") && uniqueValid(e.ExcludedMonths) &&
		(len(e.PaidMonths) == 0 || e.Kind == "expense") && uniqueValid(e.PaidMonths) &&
		(len(e.ReceivedMonths) == 0 || e.Kind == "income") && uniqueValid(e.ReceivedMonths)
}

func (e Entry) Active(m Month) bool {
	if !m.Valid() || e.Start > m {
		return false
	}
	if e.Frequency == "once" {
		return e.Start == m
	}
	return e.Frequency == "monthly" && (e.End == "" || e.End >= m) && !contains(e.ExcludedMonths, m)
}

func (e Entry) Marked(m Month) bool {
	if e.Kind == "expense" {
		return contains(e.PaidMonths, m)
	}
	return contains(e.ReceivedMonths, m)
}

func (e Entry) SetMarked(m Month, marked bool) (Entry, error) {
	if !e.Valid() || !m.Valid() {
		return Entry{}, ErrInvalid
	}
	if !e.Active(m) {
		return Entry{}, ErrNotFound
	}
	values := e.ReceivedMonths
	if e.Kind == "expense" {
		values = e.PaidMonths
	}
	values = without(values, m)
	if marked {
		values = append(values, m)
	}
	if e.Kind == "expense" {
		e.PaidMonths = values
	} else {
		e.ReceivedMonths = values
	}
	return e, nil
}

func (e Entry) Exclude(m Month) (Entry, error) {
	if !e.Valid() || !m.Valid() || e.Frequency != "monthly" {
		return Entry{}, ErrInvalid
	}
	if !e.Active(m) {
		return e, nil
	}
	e.ExcludedMonths = append(append([]Month(nil), e.ExcludedMonths...), m)
	e.PaidMonths = without(e.PaidMonths, m)
	e.ReceivedMonths = without(e.ReceivedMonths, m)
	return e, nil
}

// SaveEntry preserves recurring exceptions and still-applicable monthly marks
// when the series is edited, as in the reference frontend.
func SaveEntry(entries []Entry, categories []Category, fields Entry) ([]Entry, error) {
	var previous *Entry
	for i := range entries {
		if entries[i].ID == fields.ID {
			previous = &entries[i]
			break
		}
	}
	if fields.CategoryID == "other-"+fields.Kind {
		fields.CategoryID = ""
	}
	if fields.CategoryID != "" {
		var found *Category
		for i := range categories {
			if categories[i].ID == fields.CategoryID && categories[i].Kind == fields.Kind {
				found = &categories[i]
				break
			}
		}
		if found == nil {
			return nil, ErrInvalid
		}
		if found.Archived && (previous == nil || previous.CategoryID != fields.CategoryID) {
			return nil, ErrConflict
		}
	}
	// The input form does not control exceptions or monthly marks.
	fields.ExcludedMonths, fields.PaidMonths, fields.ReceivedMonths = nil, nil, nil
	if previous != nil {
		if fields.Frequency == "monthly" {
			fields.ExcludedMonths = append([]Month(nil), previous.ExcludedMonths...)
		}
		marks := previous.ReceivedMonths
		if fields.Kind == "expense" {
			marks = previous.PaidMonths
		}
		for _, m := range marks {
			if fields.Active(m) {
				if fields.Kind == "expense" {
					fields.PaidMonths = append(fields.PaidMonths, m)
				} else {
					fields.ReceivedMonths = append(fields.ReceivedMonths, m)
				}
			}
		}
	}
	if !fields.Valid() {
		return nil, ErrInvalid
	}
	result := make([]Entry, 0, len(entries)+1)
	for _, e := range entries {
		if e.ID != fields.ID {
			result = append(result, e)
		}
	}
	return append(result, fields), nil
}

type Totals struct {
	Income  int64 `json:"income"`
	Expense int64 `json:"expense"`
	Balance int64 `json:"balance"`
}

func add(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

func Calculate(entries []Entry, m Month) (Totals, error) {
	if !m.Valid() {
		return Totals{}, ErrInvalid
	}
	var t Totals
	for _, e := range entries {
		if !e.Valid() {
			return Totals{}, ErrInvalid
		}
		if !e.Active(m) {
			continue
		}
		var err error
		if e.Kind == "income" {
			t.Income, err = add(t.Income, e.Amount)
		} else {
			t.Expense, err = add(t.Expense, e.Amount)
		}
		if err != nil {
			return Totals{}, err
		}
	}
	var err error
	t.Balance, err = add(t.Income, -t.Expense)
	return t, err
}

type CategoryTotal struct {
	CategoryID string `json:"categoryId"`
	Amount     int64  `json:"amount"`
}

// Expenses counts active monthly occurrences in an inclusive month range.
func Expenses(entries []Entry, from, to Month) ([]CategoryTotal, error) {
	if !from.Valid() || !to.Valid() || from > to {
		return nil, ErrInvalid
	}
	totals := make(map[string]int64)
	index := func(m Month) int {
		s := string(m)
		return int(s[0]-'0')*12000 + int(s[1]-'0')*1200 + int(s[2]-'0')*120 + int(s[3]-'0')*12 + int(s[5]-'0')*10 + int(s[6]-'0') - 1
	}
	for _, e := range entries {
		if !e.Valid() {
			return nil, ErrInvalid
		}
		if e.Kind != "expense" {
			continue
		}
		count := 0
		if e.Frequency == "once" {
			if e.Start >= from && e.Start <= to {
				count = 1
			}
		} else {
			a, b := from, to
			if e.Start > a {
				a = e.Start
			}
			if e.End != "" && e.End < b {
				b = e.End
			}
			if a <= b {
				count = index(b) - index(a) + 1
				for _, m := range e.ExcludedMonths {
					if m >= a && m <= b {
						count--
					}
				}
			}
		}
		if count == 0 {
			continue
		}
		if e.Amount > math.MaxInt64/int64(count) {
			return nil, ErrOverflow
		}
		id := e.CategoryID
		if id == "" {
			id = "other-expense"
		}
		n, err := add(totals[id], e.Amount*int64(count))
		if err != nil {
			return nil, err
		}
		totals[id] = n
	}
	result := make([]CategoryTotal, 0, len(totals))
	for id, amount := range totals {
		result = append(result, CategoryTotal{id, amount})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Amount != result[j].Amount {
			return result[i].Amount > result[j].Amount
		}
		return result[i].CategoryID < result[j].CategoryID
	})
	return result, nil
}
