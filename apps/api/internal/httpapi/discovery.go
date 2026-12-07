package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"hireloop/api/internal/applications"
	"hireloop/api/internal/discovery"
)

// discoveryJSONBodyLimit bounds every discovery request body. Preference lists
// are capped by discovery.Preferences.Validate; this bounds the envelope.
const discoveryJSONBodyLimit = 16 << 10

// registerDiscoveryRoutes wires the owner-scoped discovery API. The owner comes
// only from authenticate. A nil store keeps every route closed with 503, so the
// feature is inert unless the process is configured with a store.
func registerDiscoveryRoutes(mux *http.ServeMux, authenticate func(http.ResponseWriter, *http.Request) (user, bool), store discovery.Store) {
	mux.HandleFunc("GET /api/discovery", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			discoveryUnavailable(w)
			return
		}
		page, err := store.List(r.Context(), u.ID, time.Now().UTC())
		if err != nil {
			discoveryUnavailable(w)
			return
		}
		writeJSONNoStore(w, http.StatusOK, page)
	})
	mux.HandleFunc("GET /api/discovery/preferences", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			discoveryUnavailable(w)
			return
		}
		prefs, err := store.GetPreferences(r.Context(), u.ID)
		if err != nil {
			discoveryUnavailable(w)
			return
		}
		writeJSONNoStore(w, http.StatusOK, prefs)
	})
	mux.HandleFunc("PUT /api/discovery/preferences", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			discoveryUnavailable(w)
			return
		}
		var in struct {
			RoleKeywords  []string `json:"role_keywords"`
			Locations     []string `json:"locations"`
			RemotePolicy  string   `json:"remote_policy"`
			VisaRequired  bool     `json:"visa_required"`
			SalaryMin     *int64   `json:"salary_min"`
			HiddenSources []string `json:"hidden_sources"`
			Stamp         string   `json:"stamp"`
		}
		if !decodeDiscoveryRequest(w, r, &in) {
			return
		}
		prefs := discovery.Preferences{
			RoleKeywords:  in.RoleKeywords,
			Locations:     in.Locations,
			RemotePolicy:  discovery.RemotePolicy(in.RemotePolicy),
			VisaRequired:  in.VisaRequired,
			SalaryMin:     in.SalaryMin,
			HiddenSources: in.HiddenSources,
		}
		if prefs.Validate() != nil || len(in.Stamp) > 64 {
			http.Error(w, "invalid discovery preferences", http.StatusBadRequest)
			return
		}
		saved, err := store.SavePreferences(r.Context(), u.ID, in.Stamp, prefs)
		switch {
		case errors.Is(err, discovery.ErrStalePreferences):
			http.Error(w, "discovery preferences changed; reload before saving", http.StatusConflict)
		case err != nil:
			discoveryUnavailable(w)
		default:
			writeJSONNoStore(w, http.StatusOK, saved)
		}
	})
	// Saving is an explicit user action that only creates a SAVED tracker entry.
	// The body must carry confirm=true; the listing ID comes from the path.
	mux.HandleFunc("POST /api/discovery/listings/{id}/save", func(w http.ResponseWriter, r *http.Request) {
		u, ok := authenticate(w, r)
		if !ok {
			return
		}
		if store == nil {
			discoveryUnavailable(w)
			return
		}
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if !decodeDiscoveryRequest(w, r, &in) {
			return
		}
		if !in.Confirm {
			http.Error(w, "saving requires confirmation", http.StatusBadRequest)
			return
		}
		if !applications.ValidID(r.PathValue("id")) {
			http.Error(w, "listing not found", http.StatusNotFound)
			return
		}
		result, err := store.SaveToTracker(r.Context(), u.ID, r.PathValue("id"))
		switch {
		case errors.Is(err, discovery.ErrListingNotFound):
			http.Error(w, "listing not found", http.StatusNotFound)
		case err != nil:
			discoveryUnavailable(w)
		case result.AlreadySaved:
			writeJSONNoStore(w, http.StatusOK, result)
		default:
			writeJSONNoStore(w, http.StatusCreated, result)
		}
	})
}

// decodeDiscoveryRequest is strict: unknown fields, trailing data, and bodies
// over discoveryJSONBodyLimit are rejected before any store is touched.
func decodeDiscoveryRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, discoveryJSONBodyLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid discovery request", http.StatusBadRequest)
		return false
	}
	return true
}

func discoveryUnavailable(w http.ResponseWriter) {
	http.Error(w, "discovery unavailable", http.StatusServiceUnavailable)
}
