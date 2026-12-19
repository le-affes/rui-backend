package domain

import "errors"

var ErrIncompleteRules = errors.New("incomplete series rule history")

// SeriesRule is an immutable occurrence-validity rule written after an edit.
type SeriesRule struct {
	Sequence  int64
	Kind      string
	Frequency string
	Start     Month
	End       Month
}

func (r SeriesRule) valid() bool {
	return r.Sequence >= 0 && (r.Kind == "income" || r.Kind == "expense") &&
		(r.Frequency == "once" || r.Frequency == "monthly") && r.Start.Valid() &&
		(r.End == "" || r.End.Valid() && r.End >= r.Start)
}
func (r SeriesRule) active(month Month) bool {
	if month < r.Start {
		return false
	}
	if r.Frequency == "once" {
		return month == r.Start
	}
	return r.End == "" || month <= r.End
}

// OccurrenceState stores the mark and exclusion independently of the series.
type OccurrenceState struct {
	Excluded       bool
	ExclusionEpoch int64
	Marked         bool
	MarkedKind     string
	MarkedAt       int64
}

// EffectiveMark checks all rules after the mark. Missing, duplicated, or
// unordered rules fail closed; a previously invalidated mark cannot reappear.
func EffectiveMark(month Month, current SeriesRule, exclusionEpoch int64, occurrence OccurrenceState, subsequent []SeriesRule) (bool, error) {
	if !month.Valid() || !current.valid() || exclusionEpoch < 0 || occurrence.ExclusionEpoch < 0 || occurrence.MarkedAt < 0 {
		return false, ErrInvalid
	}
	if !occurrence.Marked {
		return false, nil
	}
	if occurrence.MarkedKind != "income" && occurrence.MarkedKind != "expense" {
		return false, ErrInvalid
	}
	if occurrence.MarkedAt > current.Sequence {
		return false, ErrIncompleteRules
	}
	if int64(len(subsequent)) != current.Sequence-occurrence.MarkedAt {
		return false, ErrIncompleteRules
	}
	valid := occurrence.MarkedKind == current.Kind && current.active(month) && !(occurrence.Excluded && occurrence.ExclusionEpoch == exclusionEpoch)
	for i, rule := range subsequent {
		if !rule.valid() || rule.Sequence != occurrence.MarkedAt+int64(i)+1 {
			return false, ErrIncompleteRules
		}
		if rule.Kind != occurrence.MarkedKind || !rule.active(month) {
			valid = false
		}
		if rule.Sequence == current.Sequence && rule != current {
			return false, ErrIncompleteRules
		}
	}
	return valid, nil
}
