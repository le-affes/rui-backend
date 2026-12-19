package domain

import (
	"errors"
	"testing"
)

func TestEffectiveMarkDoesNotReappearAfterInvalidatingEdits(t *testing.T) {
	mark := OccurrenceState{Marked: true, MarkedKind: "expense", MarkedAt: 1}
	short := SeriesRule{Sequence: 2, Kind: "expense", Frequency: "monthly", Start: "2026-01", End: "2026-06"}
	extended := SeriesRule{Sequence: 3, Kind: "expense", Frequency: "monthly", Start: "2026-01", End: "2026-12"}
	got, err := EffectiveMark("2026-10", extended, 0, mark, []SeriesRule{short, extended})
	if err != nil || got {
		t.Fatalf("got=%v error=%v", got, err)
	}
	if _, err = EffectiveMark("2026-10", extended, 0, mark, []SeriesRule{extended}); !errors.Is(err, ErrIncompleteRules) {
		t.Fatal(err)
	}
	mark.MarkedAt = 3
	got, err = EffectiveMark("2026-10", extended, 0, mark, nil)
	if err != nil || !got {
		t.Fatalf("got=%v error=%v", got, err)
	}
}

func TestEffectiveMarkHonorsKindAndExclusionEpoch(t *testing.T) {
	mark := OccurrenceState{Marked: true, MarkedKind: "expense", MarkedAt: 1, Excluded: true, ExclusionEpoch: 2}
	rule := SeriesRule{Sequence: 1, Kind: "expense", Frequency: "monthly", Start: "2026-01"}
	got, err := EffectiveMark("2026-10", rule, 2, mark, nil)
	if err != nil || got {
		t.Fatalf("got=%v error=%v", got, err)
	}
	got, err = EffectiveMark("2026-10", rule, 3, mark, nil)
	if err != nil || !got {
		t.Fatalf("got=%v error=%v", got, err)
	}
	changed := SeriesRule{Sequence: 2, Kind: "income", Frequency: "monthly", Start: "2026-01"}
	restored := SeriesRule{Sequence: 3, Kind: "expense", Frequency: "monthly", Start: "2026-01"}
	got, err = EffectiveMark("2026-10", restored, 3, mark, []SeriesRule{changed, restored})
	if err != nil || got {
		t.Fatalf("got=%v error=%v", got, err)
	}
}
