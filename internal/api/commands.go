package api

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"rui/internal/domain"
)

type entryInput struct {
	Name       string       `json:"name"`
	Kind       string       `json:"kind"`
	Amount     int64        `json:"amount"`
	Frequency  string       `json:"frequency"`
	Start      domain.Month `json:"start"`
	End        domain.Month `json:"end,omitempty"`
	CategoryID string       `json:"categoryId,omitempty"`
}

func (in entryInput) entry() domain.Entry {
	return domain.Entry{Name: in.Name, Kind: in.Kind, Amount: in.Amount, Frequency: in.Frequency, Start: in.Start, End: in.End, CategoryID: in.CategoryID}
}

type categoryInput struct {
	Name  string `json:"name"`
	Icon  string `json:"icon"`
	Kind  string `json:"kind"`
	Color string `json:"color"`
}

func (in categoryInput) category() domain.Category {
	return domain.Category{Name: in.Name, Icon: in.Icon, Kind: in.Kind, Color: in.Color}
}

func decodeBody(w http.ResponseWriter, r *http.Request, value any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return domain.ErrInvalid
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	d.DisallowUnknownFields()
	if err = d.Decode(value); err != nil {
		return domain.ErrInvalid
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return domain.ErrInvalid
	}
	return nil
}
func writeHeaders(r *http.Request) (string, string, error) {
	revisions, keys := r.Header.Values("X-Expected-Revision"), r.Header.Values("Idempotency-Key")
	if len(revisions) != 1 || len(keys) != 1 {
		return "", "", domain.ErrInvalid
	}
	return revisions[0], keys[0], nil
}
func method(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeError(w, 405, "method_not_allowed", "Método não permitido.")
}

func (h *Handler) writeContext(w http.ResponseWriter, r *http.Request) {
	v, err := h.commands.Context(r.Context(), principal(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, 200, v)
}
func (h *Handler) entryCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.entries(w, r)
		return
	}
	if r.Method != http.MethodPost || h.commands == nil {
		allowed := "GET"
		if h.commands != nil {
			allowed = "GET, POST"
		}
		method(w, allowed)
		return
	}
	token, op, err := writeHeaders(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	var input entryInput
	if err = decodeBody(w, r, &input); err != nil {
		writeServiceError(w, err)
		return
	}
	v, err := h.commands.CreateEntry(r.Context(), principal(r), token, op, input.entry())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, 201, v)
}
func (h *Handler) categoryCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.categories(w, r)
		return
	}
	if r.Method != http.MethodPost || h.commands == nil {
		allowed := "GET"
		if h.commands != nil {
			allowed = "GET, POST"
		}
		method(w, allowed)
		return
	}
	token, op, err := writeHeaders(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	var input categoryInput
	if err = decodeBody(w, r, &input); err != nil {
		writeServiceError(w, err)
		return
	}
	v, err := h.commands.CreateCategory(r.Context(), principal(r), token, op, input.category())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, 201, v)
}
func (h *Handler) entryResource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Method == http.MethodGet {
		v, err := h.commands.Entry(r.Context(), principal(r), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, 200, v)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		method(w, "GET, PUT, DELETE")
		return
	}
	token, op, err := writeHeaders(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		err = h.commands.DeleteEntry(r.Context(), principal(r), id, token, op)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var input entryInput
	if err = decodeBody(w, r, &input); err != nil {
		writeServiceError(w, err)
		return
	}
	v, err := h.commands.UpdateEntry(r.Context(), principal(r), id, token, op, input.entry())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, 200, v)
}
func (h *Handler) categoryResource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Method == http.MethodGet {
		v, err := h.commands.Category(r.Context(), principal(r), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, 200, v)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		method(w, "GET, PUT, DELETE")
		return
	}
	token, op, err := writeHeaders(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		err = h.commands.ArchiveCategory(r.Context(), principal(r), id, token, op)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var input categoryInput
	if err = decodeBody(w, r, &input); err != nil {
		writeServiceError(w, err)
		return
	}
	v, err := h.commands.UpdateCategory(r.Context(), principal(r), id, token, op, input.category())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, 200, v)
}
func (h *Handler) occurrenceResource(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		v, err := h.commands.Occurrence(r.Context(), principal(r), r.PathValue("id"), domain.Month(r.PathValue("month")))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, 200, v)
		return
	}
	if r.Method != http.MethodDelete {
		method(w, "GET, DELETE")
		return
	}
	h.changeOccurrence(w, r, "exclude")
}
func (h *Handler) statusResource(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		h.changeOccurrence(w, r, "mark")
		return
	}
	if r.Method == http.MethodDelete {
		h.changeOccurrence(w, r, "unmark")
		return
	}
	method(w, "PUT, DELETE")
}
func (h *Handler) changeOccurrence(w http.ResponseWriter, r *http.Request, action string) {
	token, op, err := writeHeaders(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	err = h.commands.ChangeOccurrence(r.Context(), principal(r), r.PathValue("id"), domain.Month(r.PathValue("month")), token, op, action)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(204)
}
