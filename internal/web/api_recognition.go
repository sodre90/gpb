package web

import (
	"context"
	"errors"
	"log"
	"net/http"

	"gpb/internal/recognition"
	"gpb/internal/store"
)

// The search and people half of /api/v1/. The app is released with the server and reads these
// shapes field by field.

type apiPerson struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Photos   int    `json:"photos"`
	Hidden   bool   `json:"hidden"`
	CoverURL string `json:"cover_url,omitempty"`
}

type apiSuggestion struct {
	A apiPerson `json:"a"`
	B apiPerson `json:"b"`
}

func apiPersonFor(person recognition.Person) apiPerson {
	return apiPerson{
		ID: person.ID, Name: person.Name, Photos: person.Photos, Hidden: person.Hidden,
		CoverURL: coverURL(person),
	}
}

var recognitionFailures = []struct {
	err  error
	code int
}{
	{recognition.ErrSearchOff, http.StatusConflict},
	{recognition.ErrEmptyPhrase, http.StatusBadRequest},
	{recognition.ErrServiceUnavailable, http.StatusServiceUnavailable},
	{recognition.ErrNoSuchPerson, http.StatusNotFound},
	{recognition.ErrSamePerson, http.StatusBadRequest},
	{recognition.ErrNameTooLong, http.StatusBadRequest},
	{recognition.ErrNoCover, http.StatusNotFound},
}

// writeAPIFailure answers with the plain sentence of the failure, never with what caused it.
func writeAPIFailure(w http.ResponseWriter, err error) {
	for _, failure := range recognitionFailures {
		if errors.Is(err, failure.err) {
			if failure.code == http.StatusServiceUnavailable {
				log.Printf("web: api: %v", err)
			}
			writeAPIError(w, failure.code, failure.err.Error())
			return
		}
	}
	log.Printf("web: api: %v", err)
	writeAPIError(w, http.StatusInternalServerError, "that could not be done")
}

func (s *Server) handleAPIPhotoSearch(w http.ResponseWriter, r *http.Request) {
	person, err := s.personAsked(r)
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	where := store.Where{Kind: mediaKind(r)}
	if person != nil {
		where.Person = person.ID
	}
	found, err := s.recognition.Search(r.Context(), findQuery(r), where)
	switch {
	case errors.Is(err, context.Canceled):
		return
	case err != nil:
		writeAPIFailure(w, err)
		return
	}
	offset, limit := parseAPIPagination(r)
	start := min(offset, len(found.Items))
	page := found.Items[start:min(start+limit, len(found.Items))]
	items := make([]apiItem, 0, len(page))
	for _, item := range page {
		items = append(items, apiItemFor(item))
	}
	next := start + len(items)
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"total":       len(found.Items),
		"has_more":    next < len(found.Items),
		"next_offset": next,
		"indexed":     found.Indexed,
		"library":     found.Library,
	})
}

func (s *Server) handleAPIPhotoInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	held, err := s.store.Items([]string{r.PathValue("key")})
	switch {
	case err != nil:
		writeAPIFailure(w, err)
		return
	case len(held) == 0:
		writeAPIError(w, http.StatusNotFound, "there is no such photo")
		return
	}
	found, err := s.recognition.PeopleIn(held[0])
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	described, err := s.describer.Of(held[0])
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	people := make([]apiPerson, 0, len(found.People))
	for _, person := range found.People {
		people = append(people, apiPersonFor(person))
	}
	answer := map[string]any{
		"people":            people,
		"people_state":      found.State,
		"description_state": described.State,
	}
	if described.Text != "" {
		answer["description"] = described.Text
	}
	writeVaultJSON(w, http.StatusOK, answer)
}

func (s *Server) handleAPIPeople(w http.ResponseWriter, r *http.Request) {
	everybody := r.URL.Query().Get("hidden") == "1"
	people, err := s.recognition.People(everybody)
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	suggestions, err := s.recognition.Suggestions()
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	status, err := s.recognition.Status()
	if err != nil {
		writeAPIFailure(w, err)
		return
	}

	out := make([]apiPerson, 0, len(people))
	for _, person := range people {
		out = append(out, apiPersonFor(person))
	}
	pairs := make([]apiSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		pairs = append(pairs, apiSuggestion{A: apiPersonFor(suggestion.A), B: apiPersonFor(suggestion.B)})
	}
	writeVaultJSON(w, http.StatusOK, map[string]any{
		"people":      out,
		"suggestions": pairs,
		"scanned":     status.Faces.Scanned,
		"library":     status.Faces.Library,
	})
}

func (s *Server) handleAPIPersonPatch(w http.ResponseWriter, r *http.Request) {
	id, err := personID(r.PathValue("id"))
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	var req struct {
		Name   *string `json:"name"`
		Hidden *bool   `json:"hidden"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	person, err := s.recognition.UpdatePerson(id, recognition.PersonChange{Name: req.Name, Hidden: req.Hidden})
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	writeVaultJSON(w, http.StatusOK, apiPersonFor(person))
}

func (s *Server) handleAPIPersonMerge(w http.ResponseWriter, r *http.Request) {
	id, err := personID(r.PathValue("id"))
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	var req struct {
		Other int64 `json:"other"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	person, err := s.recognition.Merge(id, req.Other)
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	writeVaultJSON(w, http.StatusOK, apiPersonFor(person))
}

func (s *Server) handleAPIPeopleKeepApart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		A int64 `json:"a"`
		B int64 `json:"b"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	if err := s.recognition.KeepApart(req.A, req.B); err != nil {
		writeAPIFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIPersonRemovePhotos(w http.ResponseWriter, r *http.Request) {
	id, err := personID(r.PathValue("id"))
	if err != nil {
		writeAPIFailure(w, err)
		return
	}
	var req struct {
		MediaKeys []string `json:"media_keys"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "malformed JSON request")
		return
	}
	switch {
	case len(req.MediaKeys) == 0:
		writeAPIError(w, http.StatusBadRequest, "media_keys must not be empty")
		return
	case len(req.MediaKeys) > maxKeysPerRequest:
		writeAPIError(w, http.StatusRequestEntityTooLarge, "too many items in one request")
		return
	}
	if err := s.recognition.RemovePhotos(id, req.MediaKeys); err != nil {
		writeAPIFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
