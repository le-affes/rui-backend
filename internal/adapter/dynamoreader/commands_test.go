package dynamoreader

import (
	"context"
	"errors"
	"testing"

	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type cleanupRepoStub struct {
	CommandRepository
	calls int
	fail  bool
}

func (s *cleanupRepoStub) DeleteEntry(_ context.Context, _ identity.Principal, old dynamo.EntryVersion, _ string) (dynamo.EntryVersion, error) {
	old.Deleted = true
	old.Revision++
	return old, nil
}
func (s *cleanupRepoStub) CleanupDeletedEntry(context.Context, identity.Principal, dynamo.EntryVersion, int) (dynamo.CleanupResult, error) {
	s.calls++
	if s.fail {
		return dynamo.CleanupResult{}, errors.New("simulated unknown result")
	}
	return dynamo.CleanupResult{Done: s.calls >= 12}, nil
}
func TestDeleteResumesBoundedCleanup(t *testing.T) {
	repo := &cleanupRepoStub{}
	store, err := NewCommandStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	p := identity.Principal{Issuer: "issuer", Subject: "synthetic"}
	previous := service.EntryVersion{Revision: 1, Epoch: "epoch"}
	if _, err = store.DeleteEntry(context.Background(), p, previous, "same-op"); !errors.Is(err, service.ErrOutcomeUnknown) || repo.calls != 10 {
		t.Fatalf("%d %v", repo.calls, err)
	}
	if _, err = store.DeleteEntry(context.Background(), p, previous, "same-op"); err != nil || repo.calls != 12 {
		t.Fatalf("%d %v", repo.calls, err)
	}
	repo.fail = true
	if _, err = store.DeleteEntry(context.Background(), p, previous, "same-op"); !errors.Is(err, service.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
}
