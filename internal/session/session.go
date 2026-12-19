// Package session models inactivity rules. It does not authenticate tokens,
// persist sessions, or make concurrent session updates safe.
package session

import (
	"errors"
	"time"
)

const Inactivity = 20 * time.Minute

var ErrInactive = errors.New("session inactive")

type Session struct {
	LastActivity time.Time
	Revoked      bool
}

// Check never changes activity. At exactly 20 minutes the session is expired.
// Rejecting clocks earlier than the stored timestamp is a fail-closed policy.
func (s Session) Check(now time.Time) error {
	if s.Revoked || s.LastActivity.IsZero() || now.IsZero() || now.Before(s.LastActivity) || !now.Before(s.LastActivity.Add(Inactivity)) {
		return ErrInactive
	}
	return nil
}

// RecordActivity models a user interaction; callers must persist it with a
// concurrency and expiration protocol. Automatic polling must call only Check.
func (s Session) RecordActivity(now time.Time) (Session, error) {
	if err := s.Check(now); err != nil {
		return Session{}, err
	}
	s.LastActivity = now
	return s, nil
}
