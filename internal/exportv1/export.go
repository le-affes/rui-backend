// Package exportv1 creates the frontend's version 1 JSON backup format.
// The caller must supply a complete, consistent snapshot of the user's data.
package exportv1

import (
	"encoding/json"
	"errors"

	"rui/internal/domain"
)

var ErrInvalidSnapshot = errors.New("invalid export snapshot")

type Snapshot struct {
	Entries    []domain.Entry
	Periods    map[domain.Month]domain.Period
	Categories []domain.Category
}

type backup struct {
	Version    int                            `json:"version"`
	Entries    []domain.Entry                 `json:"entries"`
	Periods    map[domain.Month]domain.Period `json:"periods"`
	Categories []domain.Category              `json:"categories"`
}

// Marshal validates the v1 limits and category references and emits arrays and
// an object even when the supplied slices or map are nil.
func Marshal(snapshot Snapshot) ([]byte, error) {
	if len(snapshot.Entries) > 10000 || len(snapshot.Categories) > 5000 {
		return nil, ErrInvalidSnapshot
	}
	categories := make(map[string]domain.Category, len(snapshot.Categories))
	for _, c := range snapshot.Categories {
		if !c.Valid() {
			return nil, ErrInvalidSnapshot
		}
		if _, exists := categories[c.ID]; exists {
			return nil, ErrInvalidSnapshot
		}
		categories[c.ID] = c
	}
	ids := make(map[string]bool, len(snapshot.Entries))
	for _, e := range snapshot.Entries {
		if !e.Valid() || ids[e.ID] {
			return nil, ErrInvalidSnapshot
		}
		ids[e.ID] = true
		if e.CategoryID != "" && e.CategoryID != "other-"+e.Kind {
			if c, ok := categories[e.CategoryID]; !ok || c.Kind != e.Kind {
				return nil, ErrInvalidSnapshot
			}
		}
	}
	for month, period := range snapshot.Periods {
		if !month.Valid() || !period.Valid() {
			return nil, ErrInvalidSnapshot
		}
	}
	entries := snapshot.Entries
	if entries == nil {
		entries = []domain.Entry{}
	}
	categoryList := snapshot.Categories
	if categoryList == nil {
		categoryList = []domain.Category{}
	}
	periods := snapshot.Periods
	if periods == nil {
		periods = map[domain.Month]domain.Period{}
	}
	return json.Marshal(backup{1, entries, periods, categoryList})
}
