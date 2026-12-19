package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"rui/internal/identity"
)

func TestMemoryDevicesPollingAndBoundary(t *testing.T) {
	ctx := context.Background()
	p := identity.Principal{Issuer: "issuer", Subject: "one"}
	other := identity.Principal{Issuer: "issuer", Subject: "other"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewMemory()
	m.clock = func() time.Time { return now }
	a, err := m.Start(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Start(ctx, p)
	if err != nil || a == b {
		t.Fatal("sessions not distinct", err)
	}
	if err = m.Check(ctx, other, a); !errors.Is(err, ErrInactive) {
		t.Fatal("accepted another identity", err)
	}
	now = now.Add(19 * time.Minute)
	if err = m.Check(ctx, p, a); err != nil {
		t.Fatal(err)
	}
	if err = m.Activity(ctx, p, b); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err = m.Activity(ctx, p, a); !errors.Is(err, ErrInactive) {
		t.Fatal("expired session revived", err)
	}
	if err = m.Check(ctx, p, b); err != nil {
		t.Fatal(err)
	}
	if err = m.Revoke(ctx, p, b); err != nil {
		t.Fatal(err)
	}
	if err = m.Activity(ctx, p, b); !errors.Is(err, ErrInactive) {
		t.Fatal("revoked session revived", err)
	}
}

func TestDelayedActivityChecksTimeInsideLock(t *testing.T) {
	ctx := context.Background()
	p := identity.Principal{Issuer: "issuer", Subject: "one"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewMemory()
	m.clock = func() time.Time { return now }
	token, err := m.Start(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- m.Activity(ctx, p, token) }()
	now = now.Add(Inactivity)
	m.mu.Unlock()
	if err := <-done; !errors.Is(err, ErrInactive) {
		t.Fatal("delayed activity revived session", err)
	}
}

func TestConcurrentActivityCannotUndoRevocation(t *testing.T) {
	ctx := context.Background()
	p := identity.Principal{Issuer: "issuer", Subject: "one"}
	m := NewMemory()
	token, err := m.Start(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = m.Activity(ctx, p, token) }()
	}
	if err = m.Revoke(ctx, p, token); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err = m.Check(ctx, p, token); !errors.Is(err, ErrInactive) {
		t.Fatal("revocation lost", err)
	}
}
