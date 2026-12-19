package devserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"sort"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/service"
)

// This store is deliberately limited to the synthetic development account.
// It is process-local; it is not a DynamoDB emulator or a production store.
type occurrenceKey struct {
	id    string
	month domain.Month
}
type occurrenceRecord struct {
	state    domain.OccurrenceState
	revision int64
}

func requestDigest(action string, payload any) ([32]byte, error) {
	b, err := json.Marshal(struct {
		Action  string
		Payload any
	}{action, payload})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}

// replay and record are called with m.mu held and share one operation-key
// namespace across periods, entries, categories and occurrences.
func (m *memory) replay(op, action string, payload, result any) (bool, error) {
	digest, err := requestDigest(action, payload)
	if err != nil {
		return false, err
	}
	if previous, ok := m.operations[op]; ok {
		if previous.digest != digest {
			return false, service.ErrConflict
		}
		if err := json.Unmarshal(previous.result, result); err != nil {
			return false, err
		}
		return true, nil
	}
	if op == "" || len(op) > 128 {
		return false, domain.ErrInvalid
	}
	if len(m.operations) >= 10000 {
		return false, errors.New("development operation capacity reached")
	}
	return false, nil
}
func (m *memory) record(op, action string, payload, result any) error {
	digest, err := requestDigest(action, payload)
	if err != nil {
		return err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	m.operations[op] = operation{digest: digest, result: data}
	return nil
}

func (m *memory) Epoch(_ context.Context, p identity.Principal) (string, error) {
	if err := m.check(p); err != nil {
		return "", err
	}
	return "development", nil
}
func (m *memory) GetEntry(_ context.Context, p identity.Principal, id string) (service.EntryVersion, error) {
	if err := m.check(p); err != nil {
		return service.EntryVersion{}, err
	}
	if id == "" {
		return service.EntryVersion{}, domain.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.entries[id]
	if !ok || v.Deleted {
		return service.EntryVersion{}, domain.ErrNotFound
	}
	return v, nil
}
func (m *memory) SaveEntry(_ context.Context, p identity.Principal, epoch string, previous *service.EntryVersion, entry domain.Entry, op string) (service.EntryVersion, error) {
	if err := m.check(p); err != nil {
		return service.EntryVersion{}, err
	}
	if entry.CategoryID == "other-"+entry.Kind {
		entry.CategoryID = ""
	}
	if epoch == "" || !entry.Valid() || len(entry.ExcludedMonths)+len(entry.PaidMonths)+len(entry.ReceivedMonths) != 0 {
		return service.EntryVersion{}, domain.ErrInvalid
	}
	payload := struct {
		Epoch    string
		Previous *service.EntryVersion
		Entry    domain.Entry
	}{epoch, previous, entry}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result service.EntryVersion
	if found, err := m.replay(op, "save-entry", payload, &result); err != nil || found {
		return result, err
	}
	if epoch != "development" {
		return result, service.ErrConflict
	}
	old, exists := m.entries[entry.ID]
	if previous == nil {
		if exists {
			return result, service.ErrConflict
		}
		if len(m.entries) >= 10000 {
			return result, errors.New("development entry capacity reached")
		}
		result = service.EntryVersion{Entry: entry, Revision: 1, ExclusionEpoch: 1, Epoch: epoch}
	} else {
		if previous.Epoch != epoch || previous.Deleted || previous.Entry.ID != entry.ID {
			return result, domain.ErrInvalid
		}
		if !exists || !reflect.DeepEqual(old, *previous) {
			return result, service.ErrConflict
		}
		result = service.EntryVersion{Entry: entry, Revision: previous.Revision + 1, RuleSequence: previous.RuleSequence + 1, ExclusionEpoch: previous.ExclusionEpoch, Epoch: epoch}
		if previous.Entry.Frequency == "monthly" && entry.Frequency == "once" {
			result.ExclusionEpoch++
		}
	}
	if entry.CategoryID != "" {
		category, ok := m.categories[entry.CategoryID]
		if !ok || category.Category.Kind != entry.Kind || category.Category.Archived && (previous == nil || previous.Entry.CategoryID != entry.CategoryID) {
			return service.EntryVersion{}, service.ErrConflict
		}
	}
	if err := m.record(op, "save-entry", payload, result); err != nil {
		return service.EntryVersion{}, err
	}
	m.entries[entry.ID] = result
	if previous != nil {
		m.rules[entry.ID] = append(m.rules[entry.ID], domain.SeriesRule{Sequence: result.RuleSequence, Kind: entry.Kind, Frequency: entry.Frequency, Start: entry.Start, End: entry.End})
	}
	m.revision++
	return result, nil
}
func (m *memory) DeleteEntry(_ context.Context, p identity.Principal, previous service.EntryVersion, op string) (service.EntryVersion, error) {
	if err := m.check(p); err != nil {
		return service.EntryVersion{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result service.EntryVersion
	if found, err := m.replay(op, "delete-entry", previous, &result); err != nil || found {
		return result, err
	}
	old, ok := m.entries[previous.Entry.ID]
	if !ok || previous.Deleted || !reflect.DeepEqual(old, previous) {
		return result, service.ErrConflict
	}
	result = previous
	result.Revision++
	result.Deleted = true
	if err := m.record(op, "delete-entry", previous, result); err != nil {
		return service.EntryVersion{}, err
	}
	m.entries[previous.Entry.ID] = result
	for key := range m.occurrences {
		if key.id == previous.Entry.ID {
			delete(m.occurrences, key)
		}
	}
	delete(m.rules, previous.Entry.ID)
	m.revision++
	return result, nil
}

func (m *memory) GetCategory(_ context.Context, p identity.Principal, id string) (service.CategoryVersion, error) {
	if err := m.check(p); err != nil {
		return service.CategoryVersion{}, err
	}
	if id == "" {
		return service.CategoryVersion{}, domain.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.categories[id]
	if !ok {
		return service.CategoryVersion{}, domain.ErrNotFound
	}
	return v, nil
}
func (m *memory) SaveCategory(_ context.Context, p identity.Principal, epoch string, previous *service.CategoryVersion, category domain.Category, op string) (service.CategoryVersion, error) {
	if err := m.check(p); err != nil {
		return service.CategoryVersion{}, err
	}
	if epoch == "" || !category.Valid() || category.Archived {
		return service.CategoryVersion{}, domain.ErrInvalid
	}
	payload := struct {
		Epoch    string
		Previous *service.CategoryVersion
		Category domain.Category
	}{epoch, previous, category}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result service.CategoryVersion
	if found, err := m.replay(op, "save-category", payload, &result); err != nil || found {
		return result, err
	}
	if epoch != "development" {
		return result, service.ErrConflict
	}
	old, exists := m.categories[category.ID]
	if previous == nil {
		if exists {
			return result, service.ErrConflict
		}
		if len(m.categories) >= 5000 {
			return result, errors.New("development category capacity reached")
		}
		result = service.CategoryVersion{Category: category, Revision: 1, Epoch: epoch}
	} else {
		if previous.Epoch != epoch || previous.Category.Archived || previous.Category.ID != category.ID || previous.Category.Kind != category.Kind {
			return result, domain.ErrInvalid
		}
		if !exists || old != *previous {
			return result, service.ErrConflict
		}
		result = service.CategoryVersion{Category: category, Revision: previous.Revision + 1, Epoch: epoch}
	}
	for _, other := range m.categories {
		c := other.Category
		if c.ID != category.ID && !c.Archived && c.Kind == category.Kind && domain.CategoryNameKey(c.Name) == domain.CategoryNameKey(category.Name) {
			return service.CategoryVersion{}, service.ErrConflict
		}
	}
	if err := m.record(op, "save-category", payload, result); err != nil {
		return service.CategoryVersion{}, err
	}
	m.categories[category.ID] = result
	m.revision++
	return result, nil
}
func (m *memory) ArchiveCategory(_ context.Context, p identity.Principal, previous service.CategoryVersion, op string) (service.CategoryVersion, error) {
	if err := m.check(p); err != nil {
		return service.CategoryVersion{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result service.CategoryVersion
	if found, err := m.replay(op, "archive-category", previous, &result); err != nil || found {
		return result, err
	}
	old, ok := m.categories[previous.Category.ID]
	if previous.Category.Archived {
		return result, domain.ErrInvalid
	}
	if !ok || old != previous {
		return result, service.ErrConflict
	}
	result = previous
	result.Category.Archived = true
	result.Revision++
	if err := m.record(op, "archive-category", previous, result); err != nil {
		return service.CategoryVersion{}, err
	}
	m.categories[previous.Category.ID] = result
	m.revision++
	return result, nil
}

func (m *memory) GetOccurrence(_ context.Context, p identity.Principal, id string, month domain.Month) (service.OccurrenceVersion, error) {
	if err := m.check(p); err != nil {
		return service.OccurrenceVersion{}, err
	}
	if id == "" || !month.Valid() {
		return service.OccurrenceVersion{}, domain.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[id]
	if !ok || entry.Deleted {
		return service.OccurrenceVersion{}, domain.ErrNotFound
	}
	occ := m.occurrences[occurrenceKey{id, month}]
	return service.OccurrenceVersion{Entry: entry, Month: month, State: occ.state, Revision: occ.revision, Epoch: entry.Epoch}, nil
}
func (m *memory) ChangeOccurrence(_ context.Context, p identity.Principal, previous service.OccurrenceVersion, action, op string) (service.OccurrenceVersion, error) {
	if err := m.check(p); err != nil {
		return service.OccurrenceVersion{}, err
	}
	if action != "mark" && action != "unmark" && action != "exclude" {
		return service.OccurrenceVersion{}, domain.ErrInvalid
	}
	payload := struct {
		Previous service.OccurrenceVersion
		Action   string
	}{previous, action}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result service.OccurrenceVersion
	if found, err := m.replay(op, "occurrence", payload, &result); err != nil || found {
		return result, err
	}
	entry, ok := m.entries[previous.Entry.Entry.ID]
	key := occurrenceKey{previous.Entry.Entry.ID, previous.Month}
	current := m.occurrences[key]
	if !ok || !reflect.DeepEqual(entry, previous.Entry) || current.revision != previous.Revision || current.state != previous.State || previous.Epoch != entry.Epoch {
		return result, service.ErrConflict
	}
	if !entry.Entry.Active(previous.Month) || previous.State.Excluded && previous.State.ExclusionEpoch == entry.ExclusionEpoch {
		return result, domain.ErrNotFound
	}
	if action == "exclude" && entry.Entry.Frequency != "monthly" {
		return result, domain.ErrInvalid
	}
	result = previous
	result.Revision++
	switch action {
	case "mark":
		result.State = domain.OccurrenceState{Marked: true, MarkedKind: entry.Entry.Kind, MarkedAt: entry.RuleSequence}
	case "unmark":
		result.State = domain.OccurrenceState{}
	case "exclude":
		result.State = domain.OccurrenceState{Excluded: true, ExclusionEpoch: entry.ExclusionEpoch}
	}
	if len(m.occurrences) >= 100000 && current.revision == 0 {
		return service.OccurrenceVersion{}, errors.New("development occurrence capacity reached")
	}
	if err := m.record(op, "occurrence", payload, result); err != nil {
		return service.OccurrenceVersion{}, err
	}
	m.occurrences[key] = occurrenceRecord{state: result.State, revision: result.Revision}
	m.revision++
	return result, nil
}

// materializeEntries is called while m.mu is held. It uses the same domain
// rule evaluator as the DynamoDB export and creates independent slices.
func (m *memory) materializeEntries() ([]domain.Entry, error) {
	entries := make(map[string]domain.Entry, len(m.entries))
	for id, v := range m.entries {
		if !v.Deleted {
			entries[id] = v.Entry
		}
	}
	for key, occurrence := range m.occurrences {
		entry, ok := entries[key.id]
		if !ok {
			continue
		}
		version := m.entries[key.id]
		if occurrence.state.Excluded && occurrence.state.ExclusionEpoch == version.ExclusionEpoch && entry.Frequency == "monthly" {
			entry.ExcludedMonths = append(entry.ExcludedMonths, key.month)
		}
		if occurrence.state.Marked {
			current := domain.SeriesRule{Sequence: version.RuleSequence, Kind: entry.Kind, Frequency: entry.Frequency, Start: entry.Start, End: entry.End}
			var subsequent []domain.SeriesRule
			for _, rule := range m.rules[key.id] {
				if rule.Sequence > occurrence.state.MarkedAt {
					subsequent = append(subsequent, rule)
				}
			}
			marked, err := domain.EffectiveMark(key.month, current, version.ExclusionEpoch, occurrence.state, subsequent)
			if err != nil {
				return nil, err
			}
			if marked {
				if entry.Kind == "expense" {
					entry.PaidMonths = append(entry.PaidMonths, key.month)
				} else {
					entry.ReceivedMonths = append(entry.ReceivedMonths, key.month)
				}
			}
		}
		entries[key.id] = entry
	}
	result := make([]domain.Entry, 0, len(entries))
	for _, entry := range entries {
		sort.Slice(entry.ExcludedMonths, func(i, j int) bool { return entry.ExcludedMonths[i] < entry.ExcludedMonths[j] })
		sort.Slice(entry.PaidMonths, func(i, j int) bool { return entry.PaidMonths[i] < entry.PaidMonths[j] })
		sort.Slice(entry.ReceivedMonths, func(i, j int) bool { return entry.ReceivedMonths[i] < entry.ReceivedMonths[j] })
		result = append(result, entry)
	}
	return result, nil
}
