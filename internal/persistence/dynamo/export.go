package dynamo

import (
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"rui/internal/domain"
	"rui/internal/exportv1"
)

// ExportV1 builds a frontend-compatible JSON document only from an already
// completed, consistent snapshot. Internal metadata and operation records are
// not exported. Incomplete required rule history fails closed.
func ExportV1(snapshot *Snapshot) ([]byte, error) {
	if snapshot == nil || snapshot.Epoch == "" {
		return nil, ErrInvalid
	}
	entries := map[string]EntryVersion{}
	categories := []domain.Category{}
	periods := map[domain.Month]domain.Period{}
	occurrences := []storedOccurrence{}
	rules := map[string]map[int64]domain.SeriesRule{}
	for _, item := range snapshot.Items {
		keyAttr, ok := item["sk"].(*types.AttributeValueMemberS)
		if !ok {
			return nil, errors.New("missing record key")
		}
		sk := keyAttr.Value
		switch {
		case strings.HasPrefix(sk, "ENTRY#"):
			var entry EntryVersion
			if err := attributevalue.UnmarshalMap(item, &entry); err != nil {
				return nil, err
			}
			if !validStoredEntry(entry.Entry) || entry.Revision <= 0 || entry.RuleSequence < 0 || entry.ExclusionEpoch <= 0 || entryKey(entry.Entry.ID) != sk {
				return nil, errors.New("invalid entry record")
			}
			if !entry.Deleted {
				entries[entry.Entry.ID] = entry
			}
		case strings.HasPrefix(sk, "CATEGORY#"):
			var category CategoryVersion
			if err := attributevalue.UnmarshalMap(item, &category); err != nil {
				return nil, err
			}
			if !category.Category.Valid() || category.Revision <= 0 || categoryKey(category.Category.ID) != sk {
				return nil, errors.New("invalid category record")
			}
			categories = append(categories, category.Category)
		case strings.HasPrefix(sk, "PERIOD#"):
			month := domain.Month(strings.TrimPrefix(sk, "PERIOD#"))
			var period Period
			if err := attributevalue.UnmarshalMap(item, &period); err != nil {
				return nil, err
			}
			if !month.Valid() || period.Revision <= 0 {
				return nil, errors.New("invalid period record")
			}
			if !period.IsDefault {
				value := domain.Period{From: period.From, To: period.To}
				if !value.Valid() {
					return nil, errors.New("invalid stored period")
				}
				periods[month] = value
			}
		case strings.HasPrefix(sk, "OCC#"):
			var occ storedOccurrence
			if err := attributevalue.UnmarshalMap(item, &occ); err != nil {
				return nil, err
			}
			if occ.EntryID == "" || !occ.Month.Valid() || occ.Revision <= 0 || occurrenceKey(occ.EntryID, occ.Month) != sk {
				return nil, errors.New("invalid occurrence record")
			}
			occurrences = append(occurrences, occ)
		case strings.HasPrefix(sk, "RULE#"):
			parts := strings.Split(sk, "#")
			if len(parts) != 3 || len(parts[1]) != 64 || len(parts[2]) != 20 {
				return nil, errors.New("invalid rule key")
			}
			seq, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil || seq <= 0 {
				return nil, errors.New("invalid rule sequence")
			}
			var rule domain.SeriesRule
			if err = attributevalue.Unmarshal(item["rule"], &rule); err != nil {
				return nil, err
			}
			if rule.Sequence != seq {
				return nil, errors.New("rule sequence mismatch")
			}
			if rules[parts[1]] == nil {
				rules[parts[1]] = map[int64]domain.SeriesRule{}
			}
			if _, exists := rules[parts[1]][seq]; exists {
				return nil, errors.New("duplicate rule")
			}
			rules[parts[1]][seq] = rule
		}
	}
	for _, occ := range occurrences {
		version, ok := entries[occ.EntryID]
		if !ok {
			continue
		}
		e := version.Entry
		if occ.State.ExclusionEpoch < 0 || occ.State.ExclusionEpoch > version.ExclusionEpoch || occ.State.MarkedAt < 0 || occ.State.MarkedAt > version.RuleSequence {
			return nil, errors.New("invalid occurrence state")
		}
		if occ.State.Excluded && occ.State.ExclusionEpoch == version.ExclusionEpoch && e.Frequency == "monthly" {
			e.ExcludedMonths = append(e.ExcludedMonths, occ.Month)
		}
		if occ.State.Marked {
			if version.RuleSequence-occ.State.MarkedAt > int64(len(rules[entryHash(e.ID)])) {
				return nil, domain.ErrIncompleteRules
			}
			var subsequent []domain.SeriesRule
			for seq := occ.State.MarkedAt; seq < version.RuleSequence; {
				seq++
				rule, ok := rules[entryHash(e.ID)][seq]
				if !ok {
					return nil, domain.ErrIncompleteRules
				}
				subsequent = append(subsequent, rule)
			}
			current := domain.SeriesRule{Sequence: version.RuleSequence, Kind: e.Kind, Frequency: e.Frequency, Start: e.Start, End: e.End}
			marked, err := domain.EffectiveMark(occ.Month, current, version.ExclusionEpoch, occ.State, subsequent)
			if err != nil {
				return nil, err
			}
			if marked {
				if e.Kind == "expense" {
					e.PaidMonths = append(e.PaidMonths, occ.Month)
				} else {
					e.ReceivedMonths = append(e.ReceivedMonths, occ.Month)
				}
			}
		}
		version.Entry = e
		entries[occ.EntryID] = version
	}
	list := make([]domain.Entry, 0, len(entries))
	for _, version := range entries {
		e := version.Entry
		sort.Slice(e.ExcludedMonths, func(i, j int) bool { return e.ExcludedMonths[i] < e.ExcludedMonths[j] })
		sort.Slice(e.PaidMonths, func(i, j int) bool { return e.PaidMonths[i] < e.PaidMonths[j] })
		sort.Slice(e.ReceivedMonths, func(i, j int) bool { return e.ReceivedMonths[i] < e.ReceivedMonths[j] })
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	sort.Slice(categories, func(i, j int) bool { return categories[i].ID < categories[j].ID })
	return exportv1.Marshal(exportv1.Snapshot{Entries: list, Categories: categories, Periods: periods})
}
