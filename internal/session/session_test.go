package session

import (
	"errors"
	"testing"
	"time"
)

func TestPollingNeverRenewsAndExpirationBoundary(t *testing.T) {
	start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	s := Session{LastActivity: start}
	for i := 1; i < 20; i++ {
		if err := s.Check(start.Add(time.Duration(i) * time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if !s.LastActivity.Equal(start) {
		t.Fatal("check changed activity")
	}
	if err := s.Check(start.Add(20 * time.Minute)); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
	if _, err := s.RecordActivity(start.Add(20 * time.Minute)); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
}

func TestActivityRenewsOnlyActiveDevice(t *testing.T) {
	start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	a, b := Session{LastActivity: start}, Session{LastActivity: start}
	a, err := a.RecordActivity(start.Add(19 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Check(start.Add(25 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = b.Check(start.Add(25 * time.Minute)); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
	a.Revoked = true
	if _, err = a.RecordActivity(start.Add(26 * time.Minute)); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
	if err = b.Check(start.Add(-time.Second)); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
}
