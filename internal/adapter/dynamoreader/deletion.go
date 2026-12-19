package dynamoreader

import (
	"context"
	"errors"

	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
)

type DeletionRepository interface {
	BeginAccountDeletion(context.Context, identity.Principal, string, string) error
	DeleteFinancialBatch(context.Context, identity.Principal, string, string, int) (dynamo.FinancialDeletionResult, error)
}

type DeletionStore struct{ repo DeletionRepository }

func NewDeletionStore(repo DeletionRepository) (*DeletionStore, error) {
	if repo == nil {
		return nil, errors.New("deletion repository required")
	}
	return &DeletionStore{repo}, nil
}
func (s *DeletionStore) Begin(ctx context.Context, p identity.Principal, epoch, id string) error {
	return periodError(s.repo.BeginAccountDeletion(ctx, p, epoch, id))
}
func (s *DeletionStore) DeleteBatch(ctx context.Context, p identity.Principal, epoch, id string, batch int) (bool, error) {
	result, err := s.repo.DeleteFinancialBatch(ctx, p, epoch, id, batch)
	return result.FinancialDataRemoved, periodError(err)
}
