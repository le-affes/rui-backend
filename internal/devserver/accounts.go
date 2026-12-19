package devserver

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/mail"
	"strings"
	"sync"

	"rui/internal/api"
	"rui/internal/auth"
	"rui/internal/identity"
	"rui/internal/service"
	"rui/internal/session"
)

// These accounts exist exclusively in the opted-in loopback server.
type developmentAccount struct {
	principal          identity.Principal
	name, email        string
	salt, passwordHash []byte
	bearer             string
	handler            http.Handler
}

func (a *developmentAccount) Verify(_ context.Context, token string) (identity.Principal, error) {
	if subtle.ConstantTimeCompare([]byte(a.bearer), []byte(token)) != 1 {
		return identity.Principal{}, errors.New("invalid bearer")
	}
	return a.principal, nil
}

func (a *developmentAccount) CheckActive(_ context.Context, p identity.Principal) error {
	if p != a.principal {
		return errors.New("unknown account")
	}
	return nil
}

type developmentAccounts struct {
	mu       sync.RWMutex
	emails   map[string]*developmentAccount
	bearers  map[[32]byte]*developmentAccount
	sessions *session.Memory
}

func newDevelopmentAccounts(sessions *session.Memory) *developmentAccounts {
	return &developmentAccounts{emails: make(map[string]*developmentAccount),
		bearers: make(map[[32]byte]*developmentAccount), sessions: sessions}
}

type accountInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func accountError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
}

func accountPost(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		accountError(w, http.StatusMethodNotAllowed, "Método inválido.")
		return false
	}
	return true
}

func readAccountInput(w http.ResponseWriter, r *http.Request) (accountInput, bool) {
	var input accountInput
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		accountError(w, http.StatusUnsupportedMediaType, "Envie dados em JSON.")
		return input, false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		accountError(w, http.StatusBadRequest, "Dados de acesso inválidos.")
		return input, false
	}
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	input.Name = strings.TrimSpace(input.Name)
	address, err := mail.ParseAddress(input.Email)
	if err != nil || address.Address != input.Email || len(input.Email) > 254 || len(input.Password) < 8 || len(input.Password) > 256 {
		accountError(w, http.StatusBadRequest, "Informe um e-mail válido e uma senha de 8 a 256 bytes.")
		return input, false
	}
	return input, true
}

func derivePassword(password string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, 600000, 32)
}

func (a *developmentAccounts) makeAccount(input accountInput) (*developmentAccount, error) {
	var random [80]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	account := &developmentAccount{
		principal: identity.Principal{Issuer: "rui-development-only", Subject: base64.RawURLEncoding.EncodeToString(random[:16])},
		name:      input.Name, email: input.Email,
		salt:   append([]byte(nil), random[16:32]...),
		bearer: base64.RawURLEncoding.EncodeToString(random[32:64]),
	}
	var err error
	account.passwordHash, err = derivePassword(input.Password, account.salt)
	if err != nil {
		return nil, err
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	store := newMemory()
	store.owner = account.principal
	authenticator, err := auth.New(account, a.sessions, account)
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
	account.handler, err = api.NewHandlerWithCommands(authenticator, finance, periods, commands)
	return account, err
}

func (a *developmentAccounts) sendSession(w http.ResponseWriter, r *http.Request, account *developmentAccount, status int) {
	token, err := a.sessions.Start(r.Context(), account.principal)
	if err != nil {
		accountError(w, http.StatusServiceUnavailable, "Não foi possível iniciar a sessão.")
		return
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"bearer": account.bearer, "deviceSession": token, "name": account.name, "email": account.email})
}

func (a *developmentAccounts) register(w http.ResponseWriter, r *http.Request) {
	if !accountPost(w, r) {
		return
	}
	input, ok := readAccountInput(w, r)
	if !ok {
		return
	}
	if input.Name == "" || len(input.Name) > 100 {
		accountError(w, http.StatusBadRequest, "Informe um nome de até 100 bytes.")
		return
	}
	a.mu.Lock()
	if a.emails[input.Email] != nil {
		a.mu.Unlock()
		accountError(w, http.StatusConflict, "Já existe uma conta com este e-mail.")
		return
	}
	if len(a.emails) >= 100 {
		a.mu.Unlock()
		accountError(w, http.StatusServiceUnavailable, "Limite de contas locais atingido.")
		return
	}
	account, err := a.makeAccount(input)
	if err != nil {
		a.mu.Unlock()
		accountError(w, http.StatusServiceUnavailable, "Não foi possível criar a conta.")
		return
	}
	a.emails[input.Email] = account
	a.bearers[sha256.Sum256([]byte(account.bearer))] = account
	a.mu.Unlock()
	a.sendSession(w, r, account, http.StatusCreated)
}

func (a *developmentAccounts) login(w http.ResponseWriter, r *http.Request) {
	if !accountPost(w, r) {
		return
	}
	input, ok := readAccountInput(w, r)
	if !ok {
		return
	}
	a.mu.RLock()
	account := a.emails[input.Email]
	a.mu.RUnlock()
	salt := make([]byte, 16)
	if account != nil {
		salt = account.salt
	}
	hash, err := derivePassword(input.Password, salt)
	if err != nil || account == nil || subtle.ConstantTimeCompare(hash, account.passwordHash) != 1 {
		accountError(w, http.StatusUnauthorized, "E-mail ou senha inválidos.")
		return
	}
	a.sendSession(w, r, account, http.StatusOK)
}

func (a *developmentAccounts) byRequest(r *http.Request) *developmentAccount {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return nil
	}
	parts := strings.Fields(headers[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.bearers[sha256.Sum256([]byte(parts[1]))]
}

func (a *developmentAccounts) logout(w http.ResponseWriter, r *http.Request) {
	if !accountPost(w, r) {
		return
	}
	account := a.byRequest(r)
	if account == nil || a.sessions.Revoke(r.Context(), account.principal, r.Header.Get("X-Device-Session")) != nil {
		accountError(w, http.StatusUnauthorized, "Sessão encerrada.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
