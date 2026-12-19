package dynamoreader

import (
	"context"
	"errors"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type CommandRepository interface {
	ReadRevision(context.Context, identity.Principal) (string, int64, error)
	GetEntry(context.Context, identity.Principal, string) (dynamo.EntryVersion, error)
	SaveEntry(context.Context, identity.Principal, string, *dynamo.EntryVersion, domain.Entry, string) (dynamo.EntryVersion, error)
	DeleteEntry(context.Context, identity.Principal, dynamo.EntryVersion, string) (dynamo.EntryVersion, error)
	CleanupDeletedEntry(context.Context, identity.Principal, dynamo.EntryVersion, int) (dynamo.CleanupResult, error)
	GetCategory(context.Context, identity.Principal, string) (dynamo.CategoryVersion, error)
	SaveCategory(context.Context, identity.Principal, string, *dynamo.CategoryVersion, domain.Category, string) (dynamo.CategoryVersion, error)
	ArchiveCategory(context.Context, identity.Principal, dynamo.CategoryVersion, string) (dynamo.CategoryVersion, error)
	GetOccurrence(context.Context, identity.Principal, string, domain.Month) (dynamo.OccurrenceVersion, error)
	ChangeOccurrence(context.Context, identity.Principal, dynamo.OccurrenceVersion, dynamo.OccurrenceAction, string) (dynamo.OccurrenceVersion, error)
}
type CommandStore struct{ repo CommandRepository }

func NewCommandStore(repo CommandRepository) (*CommandStore, error) {
	if repo == nil {
		return nil, errors.New("command repository required")
	}
	return &CommandStore{repo}, nil
}

func entryOut(v dynamo.EntryVersion) service.EntryVersion {
	return service.EntryVersion{Entry: v.Entry, Revision: v.Revision, RuleSequence: v.RuleSequence, ExclusionEpoch: v.ExclusionEpoch, Deleted: v.Deleted, Epoch: v.Epoch}
}
func entryIn(v service.EntryVersion) dynamo.EntryVersion {
	return dynamo.EntryVersion{Entry: v.Entry, Revision: v.Revision, RuleSequence: v.RuleSequence, ExclusionEpoch: v.ExclusionEpoch, Deleted: v.Deleted, Epoch: v.Epoch}
}
func categoryOut(v dynamo.CategoryVersion) service.CategoryVersion {
	return service.CategoryVersion{Category: v.Category, Revision: v.Revision, Epoch: v.Epoch}
}
func categoryIn(v service.CategoryVersion) dynamo.CategoryVersion {
	return dynamo.CategoryVersion{Category: v.Category, Revision: v.Revision, Epoch: v.Epoch}
}
func occurrenceOut(v dynamo.OccurrenceVersion) service.OccurrenceVersion {
	return service.OccurrenceVersion{Entry: entryOut(v.Entry), Month: v.Month, State: v.State, Revision: v.Revision, Epoch: v.Epoch}
}
func occurrenceIn(v service.OccurrenceVersion) dynamo.OccurrenceVersion {
	return dynamo.OccurrenceVersion{Entry: entryIn(v.Entry), Month: v.Month, State: v.State, Revision: v.Revision, Epoch: v.Epoch}
}

func (s *CommandStore) Epoch(ctx context.Context, p identity.Principal) (string, error) {
	epoch, _, err := s.repo.ReadRevision(ctx, p)
	return epoch, periodError(err)
}
func (s *CommandStore) GetEntry(ctx context.Context, p identity.Principal, id string) (service.EntryVersion, error) {
	v, err := s.repo.GetEntry(ctx, p, id)
	return entryOut(v), periodError(err)
}
func (s *CommandStore) SaveEntry(ctx context.Context, p identity.Principal, epoch string, old *service.EntryVersion, value domain.Entry, op string) (service.EntryVersion, error) {
	var previous *dynamo.EntryVersion
	if old != nil {
		v := entryIn(*old)
		previous = &v
	}
	v, err := s.repo.SaveEntry(ctx, p, epoch, previous, value, op)
	return entryOut(v), periodError(err)
}
func (s *CommandStore) DeleteEntry(ctx context.Context, p identity.Principal, old service.EntryVersion, op string) (service.EntryVersion, error) {
	v, err := s.repo.DeleteEntry(ctx, p, entryIn(old), op)
	if err != nil {
		return service.EntryVersion{}, periodError(err)
	}
	// A successful delete leaves a tombstone that prevents child resurrection.
	// Bound the work per request; a retry with the same revision and key resumes
	// idempotent cleanup, even if the prior response or a batch result was lost.
	for i := 0; i < 10; i++ {
		result, cleanupErr := s.repo.CleanupDeletedEntry(ctx, p, v, 90)
		if cleanupErr != nil {
			return entryOut(v), service.ErrOutcomeUnknown
		}
		if result.Done {
			return entryOut(v), nil
		}
	}
	return entryOut(v), service.ErrOutcomeUnknown
}
func (s *CommandStore) GetCategory(ctx context.Context, p identity.Principal, id string) (service.CategoryVersion, error) {
	v, err := s.repo.GetCategory(ctx, p, id)
	return categoryOut(v), periodError(err)
}
func (s *CommandStore) SaveCategory(ctx context.Context, p identity.Principal, epoch string, old *service.CategoryVersion, value domain.Category, op string) (service.CategoryVersion, error) {
	var previous *dynamo.CategoryVersion
	if old != nil {
		v := categoryIn(*old)
		previous = &v
	}
	v, err := s.repo.SaveCategory(ctx, p, epoch, previous, value, op)
	return categoryOut(v), periodError(err)
}
func (s *CommandStore) ArchiveCategory(ctx context.Context, p identity.Principal, old service.CategoryVersion, op string) (service.CategoryVersion, error) {
	v, err := s.repo.ArchiveCategory(ctx, p, categoryIn(old), op)
	return categoryOut(v), periodError(err)
}
func (s *CommandStore) GetOccurrence(ctx context.Context, p identity.Principal, id string, month domain.Month) (service.OccurrenceVersion, error) {
	v, err := s.repo.GetOccurrence(ctx, p, id, month)
	return occurrenceOut(v), periodError(err)
}
func (s *CommandStore) ChangeOccurrence(ctx context.Context, p identity.Principal, old service.OccurrenceVersion, action, op string) (service.OccurrenceVersion, error) {
	v, err := s.repo.ChangeOccurrence(ctx, p, occurrenceIn(old), dynamo.OccurrenceAction(action), op)
	return occurrenceOut(v), periodError(err)
}
