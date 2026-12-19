package service

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"

	"rui/internal/domain"
	"rui/internal/identity"
)

type commandStub struct {
	CommandStore
	saved EntryVersion
	prior *EntryVersion
	calls int
}

type lostResponseStore struct {
	CommandStore
	calls  int
	first  EntryVersion
	lastID string
}

func (s *lostResponseStore) GetEntry(context.Context, identity.Principal, string) (EntryVersion, error) {
	return s.first, nil
}
func (s *lostResponseStore) SaveEntry(_ context.Context, _ identity.Principal, epoch string, previous *EntryVersion, value domain.Entry, op string) (EntryVersion, error) {
	s.calls++
	if previous == nil || !reflect.DeepEqual(*previous, s.first) || epoch != s.first.Epoch || op != "same-operation" {
		return EntryVersion{}, errors.New("retry changed original request")
	}
	if s.calls == 1 {
		s.lastID = value.ID
		return EntryVersion{}, ErrOutcomeUnknown
	}
	if value.ID != s.lastID {
		return EntryVersion{}, errors.New("retry changed resource")
	}
	return EntryVersion{Entry: value, Revision: previous.Revision + 1, RuleSequence: previous.RuleSequence + 1, ExclusionEpoch: previous.ExclusionEpoch, Epoch: epoch}, nil
}

func TestCommandRetryPreservesOriginalAfterUnknownOutcome(t *testing.T) {
	p := identity.Principal{Issuer: "issuer", Subject: "subject"}
	previous := EntryVersion{Entry: domain.Entry{ID: "id", Name: "Before", Kind: "income", Amount: 100, Frequency: "monthly", Start: "2026-01"}, Revision: 1, ExclusionEpoch: 1, Epoch: "epoch"}
	store := &lostResponseStore{first: previous}
	c, _ := NewCommands(store, []byte("0123456789abcdef0123456789abcdef"))
	resource, err := c.Entry(context.Background(), p, "id")
	if err != nil {
		t.Fatal(err)
	}
	updated := previous.Entry
	updated.Name = "After"
	if _, err = c.UpdateEntry(context.Background(), p, "id", resource.Revision, "same-operation", updated); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	result, err := c.UpdateEntry(context.Background(), p, "id", resource.Revision, "same-operation", updated)
	if err != nil || result.Entry.Name != "After" || store.calls != 2 {
		t.Fatalf("%+v %v", result, err)
	}
}

func (s *commandStub) Epoch(context.Context, identity.Principal) (string, error) { return "epoch", nil }
func (s *commandStub) GetEntry(context.Context, identity.Principal, string) (EntryVersion, error) {
	return s.saved, nil
}
func (s *commandStub) SaveEntry(_ context.Context, _ identity.Principal, epoch string, previous *EntryVersion, value domain.Entry, _ string) (EntryVersion, error) {
	s.calls++
	s.prior = previous
	return EntryVersion{Entry: value, Revision: 2, RuleSequence: 1, ExclusionEpoch: 1, Epoch: epoch}, nil
}

func TestCommandRevisionConfidentialityBindingAndRotation(t *testing.T) {
	p := identity.Principal{Issuer: "issuer", Subject: "synthetic"}
	other := identity.Principal{Issuer: "issuer", Subject: "other"}
	previous := EntryVersion{Entry: domain.Entry{ID: "id", Name: "private synthetic name", Kind: "income", Amount: 100, Frequency: "once", Start: "2026-12"}, Revision: 1, ExclusionEpoch: 1, Epoch: "epoch"}
	store := &commandStub{saved: previous}
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	old, err := NewCommands(store, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := old.Entry(context.Background(), p, "id")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(resource.Revision)
	if err != nil || strings.Contains(string(raw), previous.Entry.Name) {
		t.Fatal("revision leaked resource contents", err)
	}
	rotated, err := NewCommands(store, newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	updated := previous.Entry
	updated.Name = "updated synthetic name"
	result, err := rotated.UpdateEntry(context.Background(), p, "id", resource.Revision, "op", updated)
	if err != nil || result.Entry.Name != updated.Name || store.prior == nil || store.prior.Entry.Name != previous.Entry.Name {
		t.Fatalf("%+v %v", result, err)
	}
	for _, tc := range []struct {
		p         identity.Principal
		id, token string
	}{
		{other, "id", resource.Revision}, {p, "other", resource.Revision}, {p, "id", resource.Revision + "a"},
	} {
		if _, err = rotated.UpdateEntry(context.Background(), tc.p, tc.id, tc.token, "other-op", updated); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("bad revision accepted: %v", err)
		}
	}
	if store.calls != 1 {
		t.Fatalf("invalid revision reached store: %d", store.calls)
	}
	contextToken, err := rotated.Context(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	created, err := rotated.CreateEntry(context.Background(), p, contextToken.Revision, "stable-op", updated)
	if err != nil {
		t.Fatal(err)
	}
	again, err := rotated.CreateEntry(context.Background(), p, contextToken.Revision, "stable-op", updated)
	if err != nil || created.Entry.ID != again.Entry.ID {
		t.Fatal("creation ID changed on retry", err)
	}
}
