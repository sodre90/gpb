package web

import (
	"log"
	"net/http"
	"net/url"
	"strings"

	"gpb/internal/config"
	"gpb/internal/recognition"
)

// recognitionStanding is what the settings page says about search, faces and descriptions below their
// addresses.
type recognitionStanding struct {
	// AwaitingRestart is a file that no longer says what this process was started with, whose
	// standing would be that of the old addresses.
	AwaitingRestart bool
	Unreadable      bool
	Search          recognition.ServiceStatus
	Faces           recognition.FacesStatus
	OffersDeletion  bool
	Descriptions    descriptionStanding
}

func (s *Server) recognitionStanding(onDisk config.Config) recognitionStanding {
	standing := recognitionStanding{
		AwaitingRestart: onDisk.Search != s.cfg.Search || onDisk.Faces != s.cfg.Faces ||
			onDisk.Descriptions != s.cfg.Descriptions,
		Descriptions: s.descriptionStanding(),
	}
	status, err := s.recognition.Status()
	if err != nil {
		log.Printf("web: asking how search and faces are doing: %v", err)
		standing.Unreadable = true
		return standing
	}
	standing.Search, standing.Faces = status.Search, status.Faces

	// Faces that are not yet anybody's are face data too, and they outlast the service being
	// switched off.
	stored, err := s.store.FaceCount()
	if err != nil {
		log.Printf("web: counting the stored faces: %v", err)
	}
	standing.OffersDeletion = status.Faces.On || status.HasPeople || stored > 0 || err != nil
	return standing
}

// shownAddress hides whatever credentials an address carries: a page is not the place for them.
func shownAddress(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.User == nil {
		return address
	}
	parsed.User = url.User("hidden")
	return parsed.String()
}

// editedAddress keeps the stored address, credentials and all, when the field comes back as it was
// shown.
func editedAddress(stored, submitted string) string {
	submitted = strings.TrimSpace(submitted)
	if submitted == shownAddress(stored) {
		return stored
	}
	return submitted
}

// editedModel keeps the model when the field is emptied: a service cannot be asked for none.
func editedModel(stored, submitted string) string {
	if model := strings.TrimSpace(submitted); model != "" {
		return model
	}
	return stored
}

func editedServices(search config.Search, faces config.Faces, r *http.Request) (config.Search, config.Faces) {
	search.URL = editedAddress(search.URL, r.FormValue("search_url"))
	search.Model = editedModel(search.Model, r.FormValue("search_model"))
	search.APIKey = editedSecret(search.APIKey, r, "search_api_key")
	faces.URL = editedAddress(faces.URL, r.FormValue("faces_url"))
	faces.Model = editedModel(faces.Model, r.FormValue("faces_model"))
	return search, faces
}

// handleFacesDelete wants the confirmation from the server's side too: the box in the page is only
// as good as the browser that enforces it.
func (s *Server) handleFacesDelete(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("confirm") == "" {
		s.renderSettings(w, r, http.StatusBadRequest,
			"Nothing was deleted: tick the box that confirms it first.")
		return
	}
	stop := r.PostFormValue("stop") != ""
	if err := s.recognition.DeleteFaces(stop); err != nil {
		log.Printf("web: deleting all face data: %v", err)
		s.renderSettings(w, r, http.StatusInternalServerError, sentence(err.Error()))
		return
	}

	notice := "All face data is deleted."
	switch {
	case stop:
		notice += " gpb has stopped looking for faces."
	case s.cfg.Faces.Enabled():
		notice += " gpb starts looking again from the beginning."
	}
	backToRecognition(w, r, notice)
}

func (s *Server) handleFacesStart(w http.ResponseWriter, r *http.Request) {
	if err := s.recognition.StartFaceScanning(); err != nil {
		log.Printf("web: starting to look for faces again: %v", err)
		s.renderSettings(w, r, http.StatusInternalServerError, "Looking for faces could not be started again.")
		return
	}
	notice := "gpb looks for faces again."
	if !s.cfg.Faces.Enabled() {
		notice = "gpb will look for faces again once it has the address of a face service and has restarted."
	}
	backToRecognition(w, r, notice)
}

func backToRecognition(w http.ResponseWriter, r *http.Request, notice string) {
	query := url.Values{"notice": {notice}}
	http.Redirect(w, r, "/settings?"+query.Encode()+"#recognition", http.StatusSeeOther)
}
