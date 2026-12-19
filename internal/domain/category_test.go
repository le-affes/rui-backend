package domain

import (
	"errors"
	"testing"
)

func TestCategoriesKeepHistoryAndReserveOther(t *testing.T) {
	categories := Defaults()
	for _, c := range categories {
		if !c.Valid() {
			t.Fatalf("invalid default %+v", c)
		}
	}
	archived, err := ArchiveCategory(categories, "home")
	if err != nil {
		t.Fatal(err)
	}
	if !archived[6].Archived || archived[6].Name != "Casa" || categories[6].Archived {
		t.Fatal(archived[6])
	}
	if _, err = SaveCategory(archived, categories[6]); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	other, _ := Other("expense")
	if other.Valid() {
		t.Fatal("reserved category should not be writable")
	}
	duplicate := categories[6]
	duplicate.ID = "duplicate"
	duplicate.Name = "casa"
	if _, err = SaveCategory(categories, duplicate); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	duplicate.Kind = "income"
	if _, err = SaveCategory(categories, duplicate); err != nil {
		t.Fatal(err)
	}
}

func TestCategoryNamesUseFrontendLowercaseNotCaseFolding(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"CASA", "casa"}, {"ſ", "ſ"}, {"İ", "i\u0307"}, {"ΟΣ", "ος"}, {"ΣΟ", "σο"}, {"A\u0301", "a\u0301"},
	} {
		if got := CategoryNameKey(test.input); got != test.want {
			t.Errorf("%q => %q; want %q", test.input, got, test.want)
		}
	}
	if CategoryNameKey("ſ") == CategoryNameKey("s") {
		t.Fatal("long s must not case-fold")
	}
	c := Defaults()[0]
	c.Name = "\ufeff OUTROS\ufeff"
	if c.Valid() {
		t.Fatal("reserved name surrounded by JavaScript whitespace accepted")
	}
	c.Name = "\u0085"
	if !c.Valid() {
		t.Fatal("U+0085 is not ECMAScript trim whitespace")
	}
}
