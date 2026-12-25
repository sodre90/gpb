package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"

	"gpb/internal/recognition"
	"gpb/internal/store"
)

// Recognition is search by description and faces, as the pages and the API have it. The daemon
// hands in a *recognition.Service, which is there also with both services off.
type Recognition interface {
	SearchEnabled() bool
	FacesAvailable() (bool, error)
	Status() (recognition.Status, error)

	Search(ctx context.Context, phrase string, where store.Where) (recognition.Found, error)

	People(includeHidden bool) ([]recognition.Person, error)
	Person(id int64) (recognition.Person, error)
	PeopleIn(item store.MediaItem) (recognition.PhotoPeople, error)
	Suggestions() ([]recognition.Suggestion, error)
	UpdatePerson(id int64, change recognition.PersonChange) (recognition.Person, error)
	Merge(into, other int64) (recognition.Person, error)
	KeepApart(a, b int64) error
	RemovePhotos(person int64, mediaKeys []string) error
	Cover(ctx context.Context, person int64) (recognition.Cover, error)

	DeleteFaces(stopScanning bool) error
	StartFaceScanning() error
}

func recognitionOrBothOff(deps Deps) Recognition {
	if deps.Recognition != nil {
		return deps.Recognition
	}
	return recognition.New(recognition.Options{Store: deps.Store})
}

// Describer is the writer of descriptions as the pages and the API have it. The daemon hands in a
// *recognition.Describer, which is there also with no address to send anything to.
type Describer interface {
	Of(item store.MediaItem) (recognition.Description, error)
	Status() (recognition.DescriberStatus, error)
	DeleteAll() error
}

func describerOrOff(deps Deps) Describer {
	if deps.Describer != nil {
		return deps.Describer
	}
	return recognition.NewDescriber(recognition.DescriberOptions{Store: deps.Store})
}

// personID reads an id from an address or a form. Whatever is not a positive number is nobody's.
func personID(text string) (int64, error) {
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 {
		return 0, recognition.ErrNoSuchPerson
	}
	return id, nil
}

func (s *Server) personNamed(text string) (recognition.Person, error) {
	id, err := personID(text)
	if err != nil {
		return recognition.Person{}, err
	}
	return s.recognition.Person(id)
}

// personAsked is who the address narrows to, and nil when it names nobody at all. An id there is
// no person for is an error: a grid narrowed to nobody must never show everybody.
func (s *Server) personAsked(r *http.Request) (*recognition.Person, error) {
	if !r.URL.Query().Has("person") {
		return nil, nil
	}
	person, err := s.personNamed(r.URL.Query().Get("person"))
	if err != nil {
		return nil, err
	}
	return &person, nil
}

func failPersonPage(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, recognition.ErrNoSuchPerson):
		http.Error(w, "there is no such person", http.StatusNotFound)
	case errors.Is(err, recognition.ErrSamePerson), errors.Is(err, recognition.ErrNameTooLong):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		log.Printf("web: the people pages: %v", err)
		http.Error(w, "the people are unavailable", http.StatusInternalServerError)
	}
}

// peopleOffered says whether there is anything to show about people, which is what decides whether
// the navigation leads there.
func (s *Server) peopleOffered() bool {
	offered, err := s.recognition.FacesAvailable()
	if err != nil {
		log.Printf("web: looking for people: %v", err)
		return false
	}
	return offered
}

func personLabel(name string) string {
	if name == "" {
		return "Someone without a name"
	}
	return name
}

func coverURL(person recognition.Person) string {
	if person.CoverFace == 0 {
		return ""
	}
	version := url.Values{"v": {strconv.FormatInt(person.CoverFace, 10)}}
	return "/people/" + strconv.FormatInt(person.ID, 10) + "/cover?" + version.Encode()
}
