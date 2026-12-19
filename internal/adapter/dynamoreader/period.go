package dynamoreader

import (
	"context"
	"errors"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type PeriodRepository interface {
	GetPeriod(context.Context, identity.Principal, domain.Month) (dynamo.Period, error)
	PutPeriod(context.Context, identity.Principal, domain.Month, string, int64, *domain.Period, string) (dynamo.Period, error)
}

type PeriodStore struct{ repo PeriodRepository }

func NewPeriodStore(repo PeriodRepository) (*PeriodStore, error) {
	if repo == nil {
		return nil, errors.New("period repository required")
	}
	return &PeriodStore{repo}, nil
}

func mapPeriod(v dynamo.Period) service.PeriodVersion {
	return service.PeriodVersion{Epoch: v.Epoch, Revision: v.Revision, IsDefault: v.IsDefault, Value: domain.Period{From: v.From, To: v.To}}
}

func periodError(err error) error {
	switch {
	case errors.Is(err, dynamo.ErrInvalid):
		return domain.ErrInvalid
	case errors.Is(err, dynamo.ErrConflict), errors.Is(err, dynamo.ErrIdempotency):
		return service.ErrConflict
	case errors.Is(err, dynamo.ErrOutcomeUnknown):
		return service.ErrOutcomeUnknown
	case errors.Is(err, dynamo.ErrRetryable):
		return service.ErrOutcomeUnknown
	default:
		return err
	}
}

func (s *PeriodStore) GetPeriod(ctx context.Context, p identity.Principal, month domain.Month) (service.PeriodVersion, error) {
	v, err := s.repo.GetPeriod(ctx, p, month)
	return mapPeriod(v), periodError(err)
}

func (s *PeriodStore) PutPeriod(ctx context.Context, p identity.Principal, month domain.Month, epoch string, revision int64, value *domain.Period, opID string) (service.PeriodVersion, error) {
	v, err := s.repo.PutPeriod(ctx, p, month, epoch, revision, value, opID)
	return mapPeriod(v), periodError(err)
}
