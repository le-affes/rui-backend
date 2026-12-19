// Package devserver provides an explicitly opted-in, loopback-only server.
// All identities and data are synthetic and are lost on restart.
package devserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"rui/internal/api"
	"rui/internal/auth"
	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/service"
	"rui/internal/session"
)

var synthetic = identity.Principal{Issuer: "rui-development-only", Subject: "synthetic-user"}

type verifier struct{ hash [32]byte }

func (v verifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(v.hash[:], digest[:]) != 1 {
		return identity.Principal{}, errors.New("invalid token")
	}
	return synthetic, nil
}

type accountGuard struct{}

func (accountGuard) CheckActive(_ context.Context, p identity.Principal) error {
	if p != synthetic {
		return errors.New("unknown account")
	}
	return nil
}

type operation struct {
	digest [32]byte
	result json.RawMessage
}
type memory struct {
	mu          sync.Mutex
	owner       identity.Principal
	revision    int64
	periods     map[domain.Month]service.PeriodVersion
	operations  map[string]operation
	entries     map[string]service.EntryVersion
	categories  map[string]service.CategoryVersion
	occurrences map[occurrenceKey]occurrenceRecord
	rules       map[string][]domain.SeriesRule
}

func newMemory() *memory {
	m := &memory{owner: synthetic, revision: 1, periods: make(map[domain.Month]service.PeriodVersion), operations: make(map[string]operation), entries: make(map[string]service.EntryVersion), categories: make(map[string]service.CategoryVersion), occurrences: make(map[occurrenceKey]occurrenceRecord), rules: make(map[string][]domain.SeriesRule)}
	for _, category := range domain.Defaults() {
		m.categories[category.ID] = service.CategoryVersion{Category: category, Revision: 1, Epoch: "development"}
	}
	return m
}
func (m *memory) check(p identity.Principal) error {
	if p != m.owner {
		return service.ErrUnauthorized
	}
	return nil
}
func (m *memory) ReadRevision(_ context.Context, p identity.Principal) (string, error) {
	if err := m.check(p); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("development-%d", m.revision), nil
}
func (m *memory) ReadView(_ context.Context, p identity.Principal) (service.View, error) {
	if err := m.check(p); err != nil {
		return service.View{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	periods := make(map[domain.Month]domain.Period)
	for month, v := range m.periods {
		if !v.IsDefault {
			periods[month] = v.Value
		}
	}
	entries, err := m.materializeEntries()
	if err != nil {
		return service.View{}, err
	}
	categories := make([]domain.Category, 0, len(m.categories))
	for _, v := range m.categories {
		categories = append(categories, v.Category)
	}
	return service.View{Revision: fmt.Sprintf("development-%d", m.revision), Entries: entries, Categories: categories, Periods: periods}, nil
}
func (m *memory) GetPeriod(_ context.Context, p identity.Principal, month domain.Month) (service.PeriodVersion, error) {
	if err := m.check(p); err != nil {
		return service.PeriodVersion{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.periods[month]
	if !ok {
		v = service.PeriodVersion{Epoch: "development", IsDefault: true}
	}
	return v, nil
}
func (m *memory) PutPeriod(_ context.Context, p identity.Principal, month domain.Month, epoch string, revision int64, value *domain.Period, opID string) (service.PeriodVersion, error) {
	if err := m.check(p); err != nil {
		return service.PeriodVersion{}, err
	}
	payload := struct {
		Month    domain.Month
		Epoch    string
		Revision int64
		Value    *domain.Period
	}{month, epoch, revision, value}
	m.mu.Lock()
	defer m.mu.Unlock()
	var replay service.PeriodVersion
	found, err := m.replay(opID, "period", payload, &replay)
	if err != nil || found {
		return replay, err
	}
	old := m.periods[month]
	if epoch != "development" || old.Revision != revision {
		return service.PeriodVersion{}, service.ErrConflict
	}
	v := service.PeriodVersion{Epoch: epoch, Revision: revision + 1, IsDefault: value == nil}
	if value != nil {
		v.Value = *value
	}
	if err := m.record(opID, "period", payload, v); err != nil {
		return service.PeriodVersion{}, err
	}
	m.periods[month] = v
	m.revision++
	return v, nil
}

// New rejects production, external addresses, and missing explicit opt-in.
func New(mode, address, explicitOptIn, bearer string) (*http.Server, error) {
	return NewWithOrigin(mode, address, explicitOptIn, bearer, "")
}

// NewWithOrigin permits one explicit loopback web origin for browser testing.
// An empty origin disables CORS. This server is never a production listener.
func NewWithOrigin(mode, address, explicitOptIn, bearer, origin string) (*http.Server, error) {
	return newWithClock(mode, address, explicitOptIn, bearer, origin, time.Now)
}

func newWithClock(mode, address, explicitOptIn, bearer, origin string, clock func() time.Time) (*http.Server, error) {
	if mode != "development" || explicitOptIn != "INSECURE_SYNTHETIC_ONLY" || len(bearer) < 32 {
		return nil, errors.New("development mode, explicit synthetic-auth opt-in and a secret of at least 32 bytes are required")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("address must be a loopback IP and port")
	}
	ip := net.ParseIP(host)
	portNumber, portErr := strconv.Atoi(port)
	if ip == nil || !ip.IsLoopback() || portErr != nil || portNumber < 0 || portNumber > 65535 {
		return nil, errors.New("development server must bind to a loopback IP")
	}
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Scheme+"://"+u.Host != origin {
			return nil, errors.New("CORS origin must be an exact local HTTP origin")
		}
		host := u.Hostname()
		originIP := net.ParseIP(host)
		if host != "localhost" && (originIP == nil || !originIP.IsLoopback()) {
			return nil, errors.New("CORS origin must be loopback")
		}
		if u.Port() != "" {
			n, err := strconv.Atoi(u.Port())
			if err != nil || n < 1 || n > 65535 {
				return nil, errors.New("invalid CORS port")
			}
		}
	}
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		return nil, err
	}
	store := newMemory()
	sessions, err := session.NewMemoryWithClock(clock)
	if err != nil {
		return nil, err
	}
	verified := verifier{hash: sha256.Sum256([]byte(bearer))}
	a, err := auth.New(verified, sessions, accountGuard{})
	if err != nil {
		return nil, err
	}
	finance, err := service.NewFinance(store, key[:])
	if err != nil {
		return nil, err
	}
	periods, err := service.NewPeriods(store, key[:])
	if err != nil {
		return nil, err
	}
	commands, err := service.NewCommands(store, key[:])
	if err != nil {
		return nil, err
	}
	handler, err := api.NewHandlerWithCommands(a, finance, periods, commands)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	accounts := newDevelopmentAccounts(sessions)
	mux.HandleFunc("/_dev/register", accounts.register)
	mux.HandleFunc("/_dev/login", accounts.login)
	mux.HandleFunc("/_dev/logout", accounts.logout)
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		if account := accounts.byRequest(r); account != nil {
			account.handler.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/_dev/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		headers := r.Header.Values("Authorization")
		if len(headers) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		parts := strings.Fields(headers[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 16384 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		principal, err := verified.Verify(r.Context(), parts[1])
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		token, err := sessions.Start(r.Context(), principal)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(struct {
			DeviceSession string `json:"deviceSession"`
		}{token})
	})
	var root http.Handler = mux
	if origin != "" {
		root = withCORS(mux, origin)
	}
	return &http.Server{Addr: address, Handler: root, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32768, ErrorLog: log.New(io.Discard, "", 0)}, nil
}

func withCORS(next http.Handler, allowed string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin == allowed {
			w.Header().Set("Access-Control-Allow-Origin", allowed)
			w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Device-Session, X-Expected-Revision, Idempotency-Key")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
