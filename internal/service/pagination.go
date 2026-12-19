package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"rui/internal/domain"
	"rui/internal/identity"
)

const cursorLifetime = 5 * time.Minute

type cursor struct {
	Owner    string `json:"o"`
	Resource string `json:"r"`
	Filter   string `json:"f"`
	Revision string `json:"v"`
	Offset   int    `json:"i"`
	Limit    int    `json:"l"`
	Expires  int64  `json:"x"`
}

func ownerID(p identity.Principal) string {
	b, _ := json.Marshal([]string{p.Issuer, p.Subject})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *Finance) encodeCursor(c cursor) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	h := hmac.New(sha256.New, s.cursorKey)
	_, _ = h.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

func (s *Finance) decodeCursor(token string, p identity.Principal, resource, filter string, limit int, now time.Time) (cursor, error) {
	if len(token) > 2048 {
		return cursor{}, domain.ErrInvalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return cursor{}, domain.ErrInvalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return cursor{}, domain.ErrInvalid
	}
	valid := false
	keys := append([][]byte{s.cursorKey}, s.previousCursorKeys...)
	for _, key := range keys {
		h := hmac.New(sha256.New, key)
		_, _ = h.Write([]byte(parts[0]))
		valid = hmac.Equal(signature, h.Sum(nil)) || valid
	}
	if !valid {
		return cursor{}, domain.ErrInvalid
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return cursor{}, domain.ErrInvalid
	}
	var c cursor
	if err = json.Unmarshal(b, &c); err != nil || c.Owner != ownerID(p) || c.Resource != resource || c.Filter != filter || c.Limit != limit || c.Offset <= 0 || c.Revision == "" || now.Unix() >= c.Expires {
		return cursor{}, domain.ErrInvalid
	}
	return c, nil
}

type EntryItem struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Kind           string         `json:"kind"`
	Amount         int64          `json:"amount"`
	Frequency      string         `json:"frequency"`
	Start          domain.Month   `json:"start"`
	End            domain.Month   `json:"end,omitempty"`
	CategoryID     string         `json:"categoryId,omitempty"`
	ExcludedMonths []domain.Month `json:"excludedMonths"`
	MarkedMonths   []domain.Month `json:"markedMonths"`
}
type EntryPage struct {
	Revision   string      `json:"revision"`
	Items      []EntryItem `json:"items"`
	NextCursor *string     `json:"nextCursor"`
}
type CategoryPage struct {
	Revision   string            `json:"revision"`
	Items      []domain.Category `json:"items"`
	NextCursor *string           `json:"nextCursor"`
}

func (s *Finance) page(ctx context.Context, p identity.Principal, resource, filter, token string, limit int) (View, int, *cursor, error) {
	if !p.Valid() {
		return View{}, 0, nil, ErrUnauthorized
	}
	if limit < 1 || limit > 100 {
		return View{}, 0, nil, domain.ErrInvalid
	}
	now := time.Now()
	var previous *cursor
	if token != "" {
		c, err := s.decodeCursor(token, p, resource, filter, limit, now)
		if err != nil {
			return View{}, 0, nil, err
		}
		previous = &c
	}
	view, err := s.reader.ReadView(ctx, p)
	if err != nil {
		return View{}, 0, nil, err
	}
	if view.Revision == "" {
		return View{}, 0, nil, errors.New("missing view revision")
	}
	if previous != nil && previous.Revision != view.Revision {
		return View{}, 0, nil, ErrConflict
	}
	offset := 0
	if previous != nil {
		offset = previous.Offset
	}
	return view, offset, previous, nil
}

func (s *Finance) next(p identity.Principal, resource, filter, revision string, offset, limit, total int, previous *cursor) (*string, error) {
	if offset >= total {
		return nil, nil
	}
	expires := time.Now().Add(cursorLifetime).Unix()
	if previous != nil {
		expires = previous.Expires
	}
	token, err := s.encodeCursor(cursor{Owner: ownerID(p), Resource: resource, Filter: filter, Revision: revision, Offset: offset, Limit: limit, Expires: expires})
	if err != nil {
		return nil, err
	}
	return &token, nil
}

func (s *Finance) Entries(ctx context.Context, p identity.Principal, month domain.Month, token string, limit int) (EntryPage, error) {
	if month != "" && !month.Valid() {
		return EntryPage{}, domain.ErrInvalid
	}
	view, offset, previous, err := s.page(ctx, p, "entries", string(month), token, limit)
	if err != nil {
		return EntryPage{}, err
	}
	entries := make([]domain.Entry, 0, len(view.Entries))
	for _, e := range view.Entries {
		if !e.Valid() {
			return EntryPage{}, domain.ErrInvalid
		}
		if month == "" || e.Active(month) {
			entries = append(entries, e)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	if offset > len(entries) {
		return EntryPage{}, domain.ErrInvalid
	}
	end := offset + limit
	if end > len(entries) {
		end = len(entries)
	}
	items := make([]EntryItem, 0, end-offset)
	for _, e := range entries[offset:end] {
		excluded := append([]domain.Month{}, e.ExcludedMonths...)
		marked := e.ReceivedMonths
		if e.Kind == "expense" {
			marked = e.PaidMonths
		}
		marked = append([]domain.Month{}, marked...)
		items = append(items, EntryItem{e.ID, e.Name, e.Kind, e.Amount, e.Frequency, e.Start, e.End, e.CategoryID, excluded, marked})
	}
	next, err := s.next(p, "entries", string(month), view.Revision, end, limit, len(entries), previous)
	if err != nil {
		return EntryPage{}, err
	}
	return EntryPage{Revision: view.Revision, Items: items, NextCursor: next}, nil
}

func (s *Finance) Categories(ctx context.Context, p identity.Principal, token string, limit int) (CategoryPage, error) {
	view, offset, previous, err := s.page(ctx, p, "categories", "", token, limit)
	if err != nil {
		return CategoryPage{}, err
	}
	categories := append([]domain.Category{}, view.Categories...)
	sort.Slice(categories, func(i, j int) bool { return categories[i].ID < categories[j].ID })
	if offset > len(categories) {
		return CategoryPage{}, domain.ErrInvalid
	}
	end := offset + limit
	if end > len(categories) {
		end = len(categories)
	}
	items := append([]domain.Category{}, categories[offset:end]...)
	next, err := s.next(p, "categories", "", view.Revision, end, limit, len(categories), previous)
	if err != nil {
		return CategoryPage{}, err
	}
	return CategoryPage{Revision: view.Revision, Items: items, NextCursor: next}, nil
}
