package domain

import (
	_ "embed"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// icons.txt lists the selectable identifiers from Front/app/js/domain/icons.js.
//
//go:embed icons.txt
var iconList string

var colors = []string{"#5489b8", "#a18ac5", "#519a84", "#c58b69", "#c17886", "#69a7ae", "#8e9c62", "#a18b73"}

// CategoryNameKey matches the frontend's toLocaleLowerCase('pt-BR'). It does
// not trim or normalize: the frontend trims input at the form boundary, while
// its domain comparison itself only lowercases. Unicode-version parity with
// particular browser runtimes must still be verified using shared test vectors.
func CategoryNameKey(name string) string {
	return cases.Lower(language.BrazilianPortuguese).String(name)
}

// trimJS implements ECMAScript String.trim whitespace (which differs from Go's
// strings.TrimSpace, for example for U+FEFF and U+0085).
func trimJS(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		return r >= '\u0009' && r <= '\u000d' || r == '\u0020' || r == '\u00a0' || r == '\u1680' ||
			r >= '\u2000' && r <= '\u200a' || r == '\u2028' || r == '\u2029' || r == '\u202f' ||
			r == '\u205f' || r == '\u3000' || r == '\ufeff'
	})
}

type Category struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Icon     string `json:"icon"`
	Kind     string `json:"kind"`
	Color    string `json:"color"`
	Archived bool   `json:"archived"`
}

func (c Category) Valid() bool {
	if c.ID == "" || jsLength(c.ID) > 100 || c.ID == "other-income" || c.ID == "other-expense" ||
		trimJS(c.Name) == "" || jsLength(c.Name) > 60 || CategoryNameKey(trimJS(c.Name)) == "outros" ||
		(c.Kind != "income" && c.Kind != "expense") || c.Icon == "ellipsis" {
		return false
	}
	validIcon := false
	for _, icon := range strings.Fields(strings.TrimPrefix(iconList, "\ufeff")) {
		if c.Icon == icon {
			validIcon = true
			break
		}
	}
	validColor := false
	for _, color := range colors {
		if c.Color == color {
			validColor = true
			break
		}
	}
	return validIcon && validColor
}

func Defaults() []Category {
	return []Category{
		{"salary", "Salário", "briefcase", "income", colors[0], false},
		{"benefits", "Benefícios", "ticket", "income", colors[1], false},
		{"yield", "Rendimentos", "trending-up", "income", colors[2], false},
		{"extra", "Renda extra", "wallet", "income", colors[3], false},
		{"subscriptions", "Assinaturas", "repeat", "expense", colors[0], false},
		{"graduation", "Formatura", "graduation-cap", "expense", colors[1], false},
		{"home", "Casa", "house", "expense", colors[2], false},
		{"card", "Cartão de crédito", "credit-card", "expense", colors[3], false},
		{"health", "Saúde", "heart-pulse", "expense", colors[4], false},
		{"travel", "Viagem", "plane", "expense", colors[5], false},
	}
}

func Other(kind string) (Category, error) {
	if kind != "expense" && kind != "income" {
		return Category{}, ErrInvalid
	}
	return Category{ID: "other-" + kind, Name: "Outros", Icon: "ellipsis", Kind: kind, Color: "#929aa7"}, nil
}

func SaveCategory(categories []Category, category Category) ([]Category, error) {
	if !category.Valid() || category.Archived {
		return nil, ErrInvalid
	}
	result := append([]Category(nil), categories...)
	oldIndex := -1
	for i, c := range categories {
		if !c.Valid() {
			return nil, ErrInvalid
		}
		if c.ID == category.ID {
			if c.Archived || c.Kind != category.Kind {
				return nil, ErrConflict
			}
			oldIndex = i
			continue
		}
		if !c.Archived && c.Kind == category.Kind && CategoryNameKey(c.Name) == CategoryNameKey(category.Name) {
			return nil, ErrConflict
		}
	}
	if oldIndex < 0 {
		return append(result, category), nil
	}
	result[oldIndex] = category
	return result, nil
}

func ArchiveCategory(categories []Category, id string) ([]Category, error) {
	result := append([]Category(nil), categories...)
	for i := range result {
		if result[i].ID == id {
			result[i].Archived = true
			return result, nil
		}
	}
	return nil, ErrNotFound
}
