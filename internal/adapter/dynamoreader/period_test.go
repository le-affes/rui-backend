package dynamoreader

import (
	"context"
	"errors"
	"testing"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/persistence/dynamo"
	"rui/internal/service"
)

type periodRepoStub struct{ err error }

func (s periodRepoStub) GetPeriod(context.Context, identity.Principal, domain.Month) (dynamo.Period, error) {
	return dynamo.Period{Epoch: "epoch", Revision: 3, IsDefault: true}, s.err
}
func (s periodRepoStub) PutPeriod(context.Context, identity.Principal, domain.Month, string, int64, *domain.Period, string) (dynamo.Period, error) {
	return dynamo.Period{}, s.err
}

func TestPeriodStoreTranslatesErrors(t *testing.T) {
	for _, tc := range []struct{ input, expected error }{
		{dynamo.ErrInvalid, domain.ErrInvalid},
		{dynamo.ErrConflict, service.ErrConflict},
		{dynamo.ErrIdempotency, service.ErrConflict},
		{dynamo.ErrOutcomeUnknown, service.ErrOutcomeUnknown},
		{dynamo.ErrRetryable, service.ErrOutcomeUnknown},
	} {
		store, err := NewPeriodStore(periodRepoStub{err: tc.input})
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.PutPeriod(context.Background(), identity.Principal{}, "2026-12", "epoch", 0, nil, "op")
		if !errors.Is(err, tc.expected) {
			t.Fatalf("%v translated to %v", tc.input, err)
		}
	}
	store, _ := NewPeriodStore(periodRepoStub{})
	v, err := store.GetPeriod(context.Background(), identity.Principal{}, "2026-12")
	if err != nil || v.Epoch != "epoch" || v.Revision != 3 || !v.IsDefault {
		t.Fatalf("%+v %v", v, err)
	}
}
