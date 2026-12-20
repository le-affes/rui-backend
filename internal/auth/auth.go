// Package auth composes verified bearer identity with a device-session check.
// No production Cognito verifier or distributed session store is supplied.
package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"rui/internal/identity"
	"rui/internal/service"
)

// Verifier must verify signature, issuer, expiration, token use and client
// against trusted Cognito configuration; request claims alone are untrusted.
type Verifier interface {
	Verify(context.Context, string) (identity.Principal, error)
}
type Sessions interface {
	Start(context.Context, identity.Principal) (string, error)
	Check(context.Context, identity.Principal, string) error
	Activity(context.Context, identity.Principal, string) error
}

// AccountGuard must check the durable account state using a strongly
// consistent read and reject missing, deleting, or blocked accounts.
type AccountGuard interface {
	CheckActive(context.Context, identity.Principal) error
}
type AccountInitializer interface {
	Initialize(context.Context, identity.Principal) error
}

type Authenticator struct {
	verifier Verifier
	sessions Sessions
	accounts AccountGuard
}

func New(verifier Verifier, sessions Sessions, accounts AccountGuard) (*Authenticator, error) {
	if verifier == nil || sessions == nil || accounts == nil {
		return nil, errors.New("verified identity, session store and account guard required")
	}
	return &Authenticator{verifier, sessions, accounts}, nil
}

func device(r *http.Request) (string, bool) {
	values := r.Header.Values("X-Device-Session")
	if len(values) != 1 || len(values[0]) != 43 {
		return "", false
	}
	return values[0], true
}

func (a *Authenticator) Authenticate(ctx context.Context, r *http.Request) (identity.Principal, error) {
	headers := r.Header.Values("Authorization")
	token, ok := device(r)
	if !ok || len(headers) != 1 {
		return identity.Principal{}, service.ErrUnauthorized
	}
	parts := strings.Fields(headers[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 16384 {
		return identity.Principal{}, service.ErrUnauthorized
	}
	p, err := a.verifier.Verify(ctx, parts[1])
	if err != nil || !p.Valid() {
		return identity.Principal{}, service.ErrUnauthorized
	}
	if err := a.accounts.CheckActive(ctx, p); err != nil {
		return identity.Principal{}, service.ErrUnauthorized
	}
	if err := a.sessions.Check(ctx, p, token); err != nil {
		return identity.Principal{}, service.ErrUnauthorized
	}
	return p, nil
}

func (a *Authenticator) RecordActivity(ctx context.Context, r *http.Request, p identity.Principal) error {
	token, ok := device(r)
	if !ok {
		return service.ErrUnauthorized
	}
	if err := a.sessions.Activity(ctx, p, token); err != nil {
		return service.ErrUnauthorized
	}
	return nil
}

// StartSession authenticates Cognito and creates a new per-device secret. The
// caller does not send X-Device-Session for this bootstrap operation.
func (a *Authenticator) StartSession(ctx context.Context, r *http.Request) (string, error) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return "", service.ErrUnauthorized
	}
	parts := strings.Fields(headers[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", service.ErrUnauthorized
	}
	p, err := a.verifier.Verify(ctx, parts[1])
	if err != nil || !p.Valid() {
		return "", service.ErrUnauthorized
	}
	if initializer, ok := a.accounts.(AccountInitializer); ok {
		if err = initializer.Initialize(ctx, p); err != nil {
			return "", service.ErrUnauthorized
		}
	}
	if err = a.accounts.CheckActive(ctx, p); err != nil {
		return "", service.ErrUnauthorized
	}
	return a.sessions.Start(ctx, p)
}
