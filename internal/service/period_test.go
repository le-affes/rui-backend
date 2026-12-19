package service

import (
	"context"
	"errors"
	"testing"

	"rui/internal/domain"
	"rui/internal/identity"
)

type periodStub struct {
	v     PeriodVersion
	err   error
	calls int
}

func (s *periodStub) GetPeriod(context.Context, identity.Principal, domain.Month) (PeriodVersion, error) {
	return s.v, s.err
}
func (s *periodStub) PutPeriod(_ context.Context, _ identity.Principal, _ domain.Month, epoch string, revision int64, value *domain.Period, _ string) (PeriodVersion, error) {
	s.calls++
	if s.err != nil {
		return PeriodVersion{}, s.err
	}
	if epoch != s.v.Epoch || revision != s.v.Revision {
		return PeriodVersion{}, ErrConflict
	}
	s.v.Revision++
	s.v.IsDefault = value == nil
	if value != nil {
		s.v.Value = *value
	}
	return s.v, nil
}

func TestPeriodTokensBindIdentityMonthAndRevision(t *testing.T) {
	store := &periodStub{v: PeriodVersion{Epoch: "epoch", IsDefault: true}}
	s, err := NewPeriods(store, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p := identity.Principal{Issuer: "i", Subject: "one"}
	initial, err := s.Get(ctx, p, "2026-12")
	if err != nil || !initial.IsDefault || initial.Period.From != "2026-12-01" {
		t.Fatalf("%+v %v", initial, err)
	}
	value := domain.Period{From: "2026-12-02", To: "2026-12-31"}
	for _, tc := range []struct {
		p         identity.Principal
		month     domain.Month
		token, op string
	}{
		{identity.Principal{Issuer: "i", Subject: "two"}, "2026-12", initial.Revision, "op"},
		{p, "2027-01", initial.Revision, "op"},
		{p, "2026-12", initial.Revision + "x", "op"},
		{p, "2026-12", initial.Revision, ""},
	} {
		if _, err = s.Put(ctx, tc.p, tc.month, tc.token, tc.op, &value); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("accepted invalid token or op: %v", err)
		}
	}
	if store.calls != 0 {
		t.Fatal("invalid requests reached the store")
	}
	updated, err := s.Put(ctx, p, "2026-12", initial.Revision, "update", &value)
	if err != nil || updated.IsDefault || updated.Period != value || updated.Revision == initial.Revision {
		t.Fatalf("%+v %v", updated, err)
	}
	if _, err = s.Put(ctx, p, "2026-12", initial.Revision, "stale", &value); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	reset, err := s.Put(ctx, p, "2026-12", updated.Revision, "reset", nil)
	if err != nil || !reset.IsDefault || reset.Revision == initial.Revision {
		t.Fatalf("%+v %v", reset, err)
	}
	store.err = ErrOutcomeUnknown
	if _, err = s.Put(ctx, p, "2026-12", reset.Revision, "uncertain", &value); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
}

func TestPeriodKeyRotationKeepsOldRevisionForRetry(t *testing.T) {
	store := &periodStub{v: PeriodVersion{Epoch: "epoch", IsDefault: true}}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	old, _ := NewPeriods(store, oldKey)
	p := identity.Principal{Issuer: "i", Subject: "one"}
	initial, err := old.Get(context.Background(), p, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := NewPeriods(store, newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	oldKey[0] ^= 1 // constructor owns its verification key
	value := domain.Period{From: "2026-12-02", To: "2026-12-31"}
	if _, err = rotated.Put(context.Background(), p, "2026-12", initial.Revision, "operation", &value); err != nil {
		t.Fatal(err)
	}
	withoutPrevious, _ := NewPeriods(store, newKey)
	if _, err = withoutPrevious.Put(context.Background(), p, "2026-12", initial.Revision, "operation", &value); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal("retired key unexpectedly accepted", err)
	}
	if _, err = NewPeriods(store, newKey, []byte("short")); err == nil {
		t.Fatal("weak previous key accepted")
	}
}
