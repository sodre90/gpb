package web

import (
	"log"
	"net/http"
	"strings"

	"gpb/internal/config"
	"gpb/internal/recognition"
)

// descriptionStanding is what the settings page says about descriptions below their fields.
type descriptionStanding struct {
	Unreadable bool
	Status     recognition.DescriberStatus
	// Described leaves out the pictures that were asked about and brought nothing usable.
	Described      int
	Doing          string
	OffersDeletion bool
}

func (s *Server) descriptionStanding() descriptionStanding {
	status, err := s.describer.Status()
	if err != nil {
		log.Printf("web: asking how the descriptions are doing: %v", err)
		return descriptionStanding{Unreadable: true, OffersDeletion: true}
	}
	return descriptionStanding{
		Status:         status,
		Described:      status.Scanned - status.Unreadable,
		Doing:          describerDoing(status),
		OffersDeletion: status.On || status.Any,
	}
}

// describerDoing is one sentence about what the writer is doing or waiting for, and empty where the
// problem shown above it leaves nothing to add.
func describerDoing(status recognition.DescriberStatus) string {
	switch status.Activity {
	case recognition.OutsideHours:
		if status.Scanned >= status.Library {
			return nothingToDescribe(status)
		}
		return "gpb writes again at " + humanClock(status.Until) + "."
	case recognition.GivenUp:
		return "gpb will try again at " + humanClock(status.Until) + "."
	case recognition.AllDescribed:
		return nothingToDescribe(status)
	case recognition.WaitingForModel:
		return "gpb is waiting: its model is not loaded, or another one is being loaded."
	case recognition.ServerAsleep:
		return "The server sleeps, and gpb may not wake it."
	case recognition.ServiceBusy:
		return "The service is busy or not ready; gpb will try again shortly."
	case recognition.Writing:
		// The same is reported between two walks, when what is left could not be opened or has been
		// given up for the night, so it must not claim that something is being written just now.
		if status.Problem == "" {
			return "gpb writes the rest as it gets to them, newest first."
		}
	}
	return ""
}

func nothingToDescribe(status recognition.DescriberStatus) string {
	if status.Unreadable == 0 && status.Library > 0 {
		return "Everything backed up has been described."
	}
	return "Nothing is waiting to be described."
}

// editedDescriptions leaves the section alone when the form has no fields for it: signing in
// outlives a restart, so a page opened before gpb was upgraded can still be saved after it.
func editedDescriptions(stored config.Descriptions, r *http.Request) config.Descriptions {
	address := r.FormValue("descriptions_url")
	if !r.Form.Has("descriptions_url") {
		return stored
	}
	edited := config.Descriptions{
		URL:      editedAddress(stored.URL, address),
		Model:    editedModel(stored.Model, r.FormValue("descriptions_model")),
		Language: strings.TrimSpace(r.FormValue("descriptions_language")),
		From:     strings.TrimSpace(r.FormValue("descriptions_from")),
		Until:    strings.TrimSpace(r.FormValue("descriptions_until")),
		Wake:     r.FormValue("descriptions_wake") != "",
	}
	edited.APIKey = editedSecret(keyForAddress(stored, edited), r, "descriptions_api_key")
	return edited
}

// keyForAddress is the stored key only while the address stays the one it was typed for: a key must
// never be sent to another machine.
func keyForAddress(stored, edited config.Descriptions) string {
	if edited.BaseURL() != stored.BaseURL() {
		return ""
	}
	return stored.APIKey
}

// forgotDescriptionKey reports that a save left the stored key behind although nobody asked it to.
func forgotDescriptionKey(before, after config.Config, r *http.Request) bool {
	return before.Descriptions.APIKey != "" && after.Descriptions.APIKey == "" &&
		r.FormValue("descriptions_api_key_clear") == ""
}

const descriptionKeyForgotten = "The address of the description service changed, so its key was forgotten."

// handleDescriptionsDelete wants the confirmation from the server's side too, as deleting face data
// does.
func (s *Server) handleDescriptionsDelete(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("confirm") == "" {
		s.renderSettings(w, r, http.StatusBadRequest,
			"Nothing was deleted: tick the box that confirms it first.")
		return
	}
	if err := s.describer.DeleteAll(); err != nil {
		log.Printf("web: deleting the descriptions: %v", err)
		s.renderSettings(w, r, http.StatusInternalServerError, sentence(err.Error()))
		return
	}

	notice := "All descriptions are deleted. gpb writes none until it has the address of a " +
		"description service and has restarted."
	if s.cfg.Descriptions.Enabled() {
		notice = "All descriptions are deleted. gpb writes them again, newest photos first."
	}
	backToRecognition(w, r, notice)
}
