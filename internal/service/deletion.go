package service

import (
	"context"
	"errors"

	"rui/internal/domain"
	"rui/internal/identity"
)

// DeletionStore preserves a durable deletion tombstone independently of the
// financial partition. Begin and each batch must be safe to repeat.
type DeletionStore interface {
	Begin(context.Context, identity.Principal, string, string) error
	DeleteBatch(context.Context, identity.Principal, string, string, int) (bool, error)
}
type SessionBatchDeleter interface {
	DeleteSessionsBatch(context.Context, identity.Principal, string, string, int) (bool, error)
}

// IdentityRemover must safely repeat deletion after timeouts, treating an
// already-absent identity as success. No Cognito implementation is provided.
type IdentityRemover interface {
	Remove(context.Context, identity.Principal, string) error
}

type Deletion struct {
	store    DeletionStore
	identity IdentityRemover
}

func NewDeletion(store DeletionStore, identityProvider IdentityRemover) (*Deletion, error) {
	if store == nil || identityProvider == nil {
		return nil, errors.New("deletion store and identity provider required")
	}
	return &Deletion{store: store, identity: identityProvider}, nil
}

type DeletionProgress struct {
	FinancialDataRemoved     bool
	IdentityRemovalConfirmed bool
	// Backup and restoration reconciliation remain external; overall completion
	// is intentionally never asserted by this component.
}

// Step repeats the block before deleting one bounded batch. Caller persists the
// principal, original epoch and deletion ID in an appropriately protected job.
func (d *Deletion) Step(ctx context.Context, p identity.Principal, epoch, deletionID string, batch int) (DeletionProgress, error) {
	if !p.Valid() {
		return DeletionProgress{}, ErrUnauthorized
	}
	if epoch == "" || deletionID == "" || len(deletionID) > 128 || batch < 1 || batch > 98 {
		return DeletionProgress{}, domain.ErrInvalid
	}
	if err := d.store.Begin(ctx, p, epoch, deletionID); err != nil {
		return DeletionProgress{}, err
	}
	removed, err := d.store.DeleteBatch(ctx, p, epoch, deletionID, batch)
	if err != nil {
		return DeletionProgress{}, err
	}
	progress := DeletionProgress{FinancialDataRemoved: removed}
	if !removed {
		return progress, nil
	}
	if sessions, ok := d.store.(SessionBatchDeleter); ok {
		done := false
		for i := 0; i < 100; i++ {
			var e error
			done, e = sessions.DeleteSessionsBatch(ctx, p, epoch, deletionID, batch)
			if e != nil {
				return progress, e
			}
			if done {
				break
			}
		}
		if !done {
			return progress, ErrOutcomeUnknown
		}
	}
	if err := d.identity.Remove(ctx, p, deletionID); err != nil {
		return progress, err
	}
	progress.IdentityRemovalConfirmed = true
	return progress, nil
}
