package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/contacts"
)

// contactsBodyLimit bounds one contact request. The fields are capped far below
// this by contacts.Normalize; this bounds the envelope.
const contactsBodyLimit = 16 << 10

// registerContactRoutes wires the owner-scoped contacts API. The owner comes
// only from authenticate. A nil store keeps every route closed with 503.
func registerContactRoutes(mux *http.ServeMux, authenticate func(http.ResponseWriter, *http.Request) (user, bool), store contacts.Store) {
	mux.HandleFunc("POST /api/applications/{id}/contacts", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id, ok := contactPathID(w, r, store)
		if !ok {
			return
		}
		var in contacts.Input
		if !decodeContactRequest(w, r, &in) {
			return
		}
		created, err := store.Create(r.Context(), u.ID, id, in)
		if err != nil {
			contactFailure(w, err)
			return
		}
		writeJSONNoStore(w, http.StatusCreated, created)
	})
	mux.HandleFunc("GET /api/applications/{id}/contacts", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id, ok := contactPathID(w, r, store)
		if !ok {
			return
		}
		items, err := store.List(r.Context(), u.ID, id)
		if err != nil {
			contactFailure(w, err)
			return
		}
		writeJSONNoStore(w, http.StatusOK, struct {
			Items []contacts.Contact `json:"items"`
			Count int                `json:"count"`
		}{Items: items, Count: len(items)})
	})
	mux.HandleFunc("GET /api/contacts", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			http.Error(w, "contacts unavailable", http.StatusServiceUnavailable)
			return
		}
		items, truncated, err := store.ListAll(r.Context(), u.ID)
		if err != nil {
			contactFailure(w, err)
			return
		}
		writeJSONNoStore(w, http.StatusOK, struct {
			Items     []contacts.Contact `json:"items"`
			Count     int                `json:"count"`
			Truncated bool               `json:"truncated"`
		}{Items: items, Count: len(items), Truncated: truncated})
	})
	mux.HandleFunc("PATCH /api/contacts/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id, ok := contactPathID(w, r, store)
		if !ok {
			return
		}
		var patch contacts.Patch
		if !decodeContactRequest(w, r, &patch) {
			return
		}
		if patch.Empty() {
			http.Error(w, "no contact fields to change", http.StatusBadRequest)
			return
		}
		updated, err := store.Update(r.Context(), u.ID, id, patch)
		if err != nil {
			contactFailure(w, err)
			return
		}
		writeJSONNoStore(w, http.StatusOK, updated)
	})
	mux.HandleFunc("DELETE /api/contacts/{id}", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		id, ok := contactPathID(w, r, store)
		if !ok {
			return
		}
		if err := store.Delete(r.Context(), u.ID, id); err != nil {
			contactFailure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// contactPathID rejects the request when contacts are not configured or the
// path id is not a UUID, before any store call.
func contactPathID(w http.ResponseWriter, r *http.Request, store contacts.Store) (string, bool) {
	if store == nil {
		http.Error(w, "contacts unavailable", http.StatusServiceUnavailable)
		return "", false
	}
	id := r.PathValue("id")
	if !applications.ValidID(id) {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return "", false
	}
	return id, true
}

func decodeContactRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, contactsBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		http.Error(w, "invalid contact request", http.StatusBadRequest)
		return false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid contact request", http.StatusBadRequest)
		return false
	}
	return true
}

func contactFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contacts.ErrInvalid):
		http.Error(w, "invalid contact", http.StatusBadRequest)
	case errors.Is(err, contacts.ErrNotFound):
		http.Error(w, "contact not found", http.StatusNotFound)
	case errors.Is(err, contacts.ErrLimit):
		http.Error(w, "too many contacts for this application", http.StatusConflict)
	default:
		http.Error(w, "contacts unavailable", http.StatusServiceUnavailable)
	}
}
