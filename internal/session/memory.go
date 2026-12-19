package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"rui/internal/identity"
)

// Memory provides a process-local session store for development and tests.
// It cannot coordinate multiple servers or survive restarts.
type Memory struct {
	mu       sync.Mutex
	clock    func() time.Time
	sessions map[[32]byte]memoryRecord
}

type memoryRecord struct {
	principal identity.Principal
	session   Session
}

func NewMemory() *Memory { return &Memory{clock: time.Now, sessions: make(map[[32]byte]memoryRecord)} }

// NewMemoryWithClock supports deterministic local tests. This process-local
// store must not be used as a distributed production session store.
func NewMemoryWithClock(clock func() time.Time) (*Memory, error) {
	if clock == nil {
		return nil, errors.New("clock required")
	}
	return &Memory{clock: clock, sessions: make(map[[32]byte]memoryRecord)}, nil
}

func sessionHash(token string) ([32]byte, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(decoded), true
}

// Start creates a different unpredictable bearer secret for each device.
// Call only after a verified login and active-account authorization.
func (m *Memory) Start(ctx context.Context, p identity.Principal) (string, error) {
	if !p.Valid() {
		return "", ErrInactive
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(random[:])
	hash := sha256.Sum256(random[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := m.clock()
	if now.IsZero() {
		return "", ErrInactive
	}
	for id, record := range m.sessions {
		if record.session.Check(now) != nil {
			delete(m.sessions, id)
		}
	}
	if len(m.sessions) >= 10000 {
		return "", errors.New("development session capacity reached")
	}
	if _, exists := m.sessions[hash]; exists {
		return "", ErrInactive
	}
	m.sessions[hash] = memoryRecord{principal: p, session: Session{LastActivity: now}}
	return token, nil
}

func (m *Memory) access(ctx context.Context, p identity.Principal, token string, activity, revoke bool) error {
	hash, ok := sessionHash(token)
	if !ok || !p.Valid() {
		return ErrInactive
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	record, ok := m.sessions[hash]
	if !ok || record.principal != p {
		return ErrInactive
	}
	// Sample time after acquiring the lock: a delayed call cannot revive a
	// session whose expiry or revocation was reached while it was waiting.
	now := m.clock()
	if err := record.session.Check(now); err != nil {
		delete(m.sessions, hash)
		return err
	}
	if revoke {
		delete(m.sessions, hash)
	} else if activity {
		record.session.LastActivity = now
		m.sessions[hash] = record
	}
	return nil
}

func (m *Memory) Check(ctx context.Context, p identity.Principal, token string) error {
	return m.access(ctx, p, token, false, false)
}
func (m *Memory) Activity(ctx context.Context, p identity.Principal, token string) error {
	return m.access(ctx, p, token, true, false)
}
func (m *Memory) Revoke(ctx context.Context, p identity.Principal, token string) error {
	return m.access(ctx, p, token, false, true)
}
