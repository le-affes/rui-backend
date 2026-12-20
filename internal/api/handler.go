// Package api contains HTTP handlers. It does not provide an authenticator or
// start a listener; production wiring must supply verified identity and session.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"rui/internal/domain"
	"rui/internal/identity"
	"rui/internal/service"
)

// Authenticator must validate the token, authorization, and device session.
// No implementation is provided until those guarantees are implemented.
type Authenticator interface {
	Authenticate(context.Context, *http.Request) (identity.Principal, error)
}

type ActivityRecorder interface {
	RecordActivity(context.Context, *http.Request, identity.Principal) error
}
type SessionStarter interface {
	StartSession(context.Context, *http.Request) (string, error)
}

type Handler struct {
	auth     Authenticator
	finance  *service.Finance
	periods  *service.Periods
	commands *service.Commands
	mux      *http.ServeMux
}

// NewHandler refuses missing dependencies. Do not expose a listener using an
// authenticator that does not implement the approved security requirements.
func NewHandler(auth Authenticator, finance *service.Finance, periods ...*service.Periods) (*Handler, error) {
	if auth == nil || finance == nil || len(periods) > 1 || (len(periods) == 1 && periods[0] == nil) {
		return nil, errors.New("authenticator and finance service required")
	}
	h := &Handler{auth: auth, finance: finance, mux: http.NewServeMux()}
	if len(periods) == 1 {
		h.periods = periods[0]
		h.mux.HandleFunc("/api/v1/periods/{month}", h.period)
	}
	h.mux.HandleFunc("/api/v1/planning/{month}", h.onlyGet(h.planning))
	h.mux.HandleFunc("/api/v1/analysis/expenses", h.onlyGet(h.expenses))
	h.mux.HandleFunc("/api/v1/export", h.onlyGet(h.export))
	h.mux.HandleFunc("/api/v1/sync/revision", h.onlyGet(h.syncRevision))
	if _, ok := auth.(ActivityRecorder); ok {
		h.mux.HandleFunc("/api/v1/session/activity", h.sessionActivity)
	}
	h.mux.HandleFunc("/api/v1/entries", h.entryCollection)
	h.mux.HandleFunc("/api/v1/categories", h.categoryCollection)
	h.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "Recurso não encontrado.")
	})
	return h, nil
}

// NewHandlerWithCommands adds financial mutations while retaining the
// mandatory injected authenticator. It does not start or secure a listener.
func NewHandlerWithCommands(auth Authenticator, finance *service.Finance, periods *service.Periods, commands *service.Commands) (*Handler, error) {
	if commands == nil {
		return nil, errors.New("commands service required")
	}
	var h *Handler
	var err error
	if periods == nil {
		h, err = NewHandler(auth, finance)
	} else {
		h, err = NewHandler(auth, finance, periods)
	}
	if err != nil {
		return nil, err
	}
	h.commands = commands
	h.mux.HandleFunc("/api/v1/write-context", h.onlyGet(h.writeContext))
	h.mux.HandleFunc("/api/v1/entries/{id}", h.entryResource)
	h.mux.HandleFunc("/api/v1/categories/{id}", h.categoryResource)
	h.mux.HandleFunc("/api/v1/entries/{id}/occurrences/{month}", h.occurrenceResource)
	h.mux.HandleFunc("/api/v1/entries/{id}/status/{month}", h.statusResource)
	return h, nil
}

func (h *Handler) sessionActivity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Método não permitido.")
		return
	}
	if err := h.auth.(ActivityRecorder).RecordActivity(r.Context(), r, principal(r)); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) syncRevision(w http.ResponseWriter, r *http.Request) {
	revision, err := h.finance.Revision(r.Context(), principal(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Revision string `json:"revision"`
	}{revision})
}

type principalKey struct{}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/api/v1/session" && r.Method == http.MethodPost {
		starter, ok := h.auth.(SessionStarter)
		if !ok {
			writeServiceError(w, service.ErrUnauthorized)
			return
		}
		token, err := starter.StartSession(r.Context(), r)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, struct {
			DeviceSession string `json:"deviceSession"`
		}{token})
		return
	}
	p, err := h.auth.Authenticate(r.Context(), r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if !p.Valid() {
		writeServiceError(w, service.ErrUnauthorized)
		return
	}
	h.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
}

func (h *Handler) onlyGet(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Método não permitido.")
			return
		}
		next(w, r)
	}
}

func principal(r *http.Request) identity.Principal {
	return r.Context().Value(principalKey{}).(identity.Principal)
}

func (h *Handler) planning(w http.ResponseWriter, r *http.Request) {
	result, err := h.finance.Planning(r.Context(), principal(r), domain.Month(r.PathValue("month")))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) expenses(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	from, to := values["from"], values["to"]
	if len(from) != 1 || len(to) != 1 {
		writeError(w, http.StatusBadRequest, "invalid_request", "Informe um intervalo válido.")
		return
	}
	result, err := h.finance.Expenses(r.Context(), principal(r), domain.Month(from[0]), domain.Month(to[0]))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	data, err := h.finance.Export(r.Context(), principal(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="rui-v1.json"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func pageParams(r *http.Request) (string, int, error) {
	values := r.URL.Query()
	if len(values["cursor"]) > 1 || len(values["limit"]) > 1 {
		return "", 0, domain.ErrInvalid
	}
	limit := 50
	if v := values["limit"]; len(v) == 1 {
		n, err := strconv.Atoi(v[0])
		if err != nil || n < 1 || n > 100 {
			return "", 0, domain.ErrInvalid
		}
		limit = n
	}
	return values.Get("cursor"), limit, nil
}

func (h *Handler) entries(w http.ResponseWriter, r *http.Request) {
	token, limit, err := pageParams(r)
	if err != nil || len(r.URL.Query()["month"]) > 1 {
		writeServiceError(w, domain.ErrInvalid)
		return
	}
	result, err := h.finance.Entries(r.Context(), principal(r), domain.Month(r.URL.Query().Get("month")), token, limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) categories(w http.ResponseWriter, r *http.Request) {
	token, limit, err := pageParams(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result, err := h.finance.Categories(r.Context(), principal(r), token, limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) period(w http.ResponseWriter, r *http.Request) {
	month := domain.Month(r.PathValue("month"))
	if r.Method == http.MethodGet {
		result, err := h.periods.Get(r.Context(), principal(r), month)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, PUT, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Método não permitido.")
		return
	}
	versions, keys := r.Header.Values("X-Expected-Revision"), r.Header.Values("Idempotency-Key")
	if len(versions) != 1 || len(keys) != 1 {
		writeServiceError(w, domain.ErrInvalid)
		return
	}
	var value *domain.Period
	if r.Method == http.MethodPut {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeServiceError(w, domain.ErrInvalid)
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		decoder.DisallowUnknownFields()
		var body domain.Period
		if err = decoder.Decode(&body); err != nil {
			writeServiceError(w, domain.ErrInvalid)
			return
		}
		var extra any
		if err = decoder.Decode(&extra); err != io.EOF {
			writeServiceError(w, domain.ErrInvalid)
			return
		}
		value = &body
	}
	result, err := h.periods.Put(r.Context(), principal(r), month, versions[0], keys[0], value)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "Sessão inválida ou expirada.")
	case errors.Is(err, service.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "Acesso negado.")
	case errors.Is(err, domain.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", "Dados inválidos.")
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Recurso não encontrado.")
	case errors.Is(err, domain.ErrConflict), errors.Is(err, service.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "Os dados foram alterados. Atualize e tente novamente.")
	case errors.Is(err, service.ErrOutcomeUnknown):
		writeError(w, http.StatusServiceUnavailable, "outcome_unknown", "Resultado desconhecido. Repita a mesma operação com a mesma chave de idempotência.")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "Não foi possível concluir a operação.")
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{code, message})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"internal_error","message":"Não foi possível concluir a operação."}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
