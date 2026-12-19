package service

import (
	"context"
	"errors"
	"testing"

	"rui/internal/identity"
)

type deletionStoreStub struct {
	batches  int
	beginErr error
}

func (s *deletionStoreStub) Begin(context.Context, identity.Principal, string, string) error {
	return s.beginErr
}
func (s *deletionStoreStub) DeleteBatch(context.Context, identity.Principal, string, string, int) (bool, error) {
	s.batches++
	return s.batches >= 2, nil
}

type removalStub struct{ calls int }

func (s *removalStub) Remove(context.Context, identity.Principal, string) error {
	s.calls++
	if s.calls == 1 {
		return errors.New("simulated timeout")
	}
	return nil
}
func TestDeletionIsResumableAndNeverClaimsBackupCompletion(t *testing.T) {
	store, remover := &deletionStoreStub{}, &removalStub{}
	d, err := NewDeletion(store, remover)
	if err != nil {
		t.Fatal(err)
	}
	p := identity.Principal{Issuer: "issuer", Subject: "synthetic"}
	step := func() (DeletionProgress, error) { return d.Step(context.Background(), p, "epoch", "id", 10) }
	progress, err := step()
	if err != nil || progress.FinancialDataRemoved || remover.calls != 0 {
		t.Fatalf("%+v %v", progress, err)
	}
	progress, err = step()
	if err == nil || !progress.FinancialDataRemoved || progress.IdentityRemovalConfirmed {
		t.Fatalf("%+v %v", progress, err)
	}
	progress, err = step()
	if err != nil || !progress.FinancialDataRemoved || !progress.IdentityRemovalConfirmed || remover.calls != 2 {
		t.Fatalf("%+v %v", progress, err)
	}
	store.beginErr = errors.New("blocked")
	if _, err = step(); err == nil || remover.calls != 2 {
		t.Fatal("removal ran after failed block", err)
	}
}
