package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"gpb/internal/recognition"
)

// personCoverCacheSeconds is short although a cover's address changes with its face: a cover is a
// piece of a photo, and one erased or moved to the vault should not stay in a browser for long.
const personCoverCacheSeconds = 60 * 60

const fromSuggestions = "suggestions"

type peopleView struct {
	Cards         []personCard
	Suggestions   []suggestedPair
	Merging       *mergeChoice
	ShowingHidden bool
	HiddenCount   int
	HasPeople     bool
	Faces         recognition.FacesStatus
}

type personCard struct {
	ID       int64
	Name     string
	Label    string
	Photos   int
	Hidden   bool
	CoverURL string
}

// suggestedPair is one "are these the same person?", with the side that survives a yes worked out
// beforehand so that the page can say what would be lost.
type suggestedPair struct {
	Keeps, Goes personCard
}

// mergeChoice is "merge into": this person, and everybody they could turn out to be.
type mergeChoice struct {
	Person  personCard
	Targets []mergeTarget
}

type mergeTarget struct {
	personCard
	DropsName bool
}

func cardFor(person recognition.Person) personCard {
	return personCard{
		ID: person.ID, Name: person.Name, Label: personLabel(person.Name),
		Photos: person.Photos, Hidden: person.Hidden, CoverURL: coverURL(person),
	}
}

func cardsFor(people []recognition.Person, hidden bool) []personCard {
	var cards []personCard
	for _, person := range people {
		if person.Hidden == hidden {
			cards = append(cards, cardFor(person))
		}
	}
	return cards
}

// outranks says which of two people a merge should keep: the named one, and otherwise the one in
// more photos.
func outranks(a, b recognition.Person) bool {
	if (a.Name == "") != (b.Name == "") {
		return a.Name != ""
	}
	return a.Photos > b.Photos
}

func pairFor(suggestion recognition.Suggestion) suggestedPair {
	keeps, goes := suggestion.A, suggestion.B
	if outranks(goes, keeps) {
		keeps, goes = goes, keeps
	}
	return suggestedPair{Keeps: cardFor(keeps), Goes: cardFor(goes)}
}

func losesName(goes, keeps string) bool { return goes != "" && keeps != "" && goes != keeps }

func (p suggestedPair) LosesName() bool { return losesName(p.Goes.Name, p.Keeps.Name) }

func mergeChoiceFor(asked string, everybody []recognition.Person) (*mergeChoice, error) {
	id, err := personID(asked)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(everybody, func(person recognition.Person) bool { return person.ID == id })
	if at < 0 {
		return nil, recognition.ErrNoSuchPerson
	}
	choice := &mergeChoice{Person: cardFor(everybody[at])}
	for _, other := range everybody {
		if other.ID != id {
			choice.Targets = append(choice.Targets, mergeTarget{
				personCard: cardFor(other), DropsName: losesName(choice.Person.Name, other.Name),
			})
		}
	}
	return choice, nil
}

func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	view, err := s.peopleViewFor(r.URL.Query())
	if err != nil {
		failPersonPage(w, err)
		return
	}
	data := s.page(r, "People")
	data.Data = view
	render(w, http.StatusOK, "people", data)
}

func (s *Server) peopleViewFor(asked url.Values) (peopleView, error) {
	status, err := s.recognition.Status()
	if err != nil {
		return peopleView{}, err
	}
	everybody, err := s.recognition.People(true)
	if err != nil {
		return peopleView{}, err
	}
	view := peopleView{
		Faces:       status.Faces,
		HasPeople:   len(everybody) > 0,
		HiddenCount: len(cardsFor(everybody, true)),
	}
	switch {
	case asked.Has("merge"):
		view.Merging, err = mergeChoiceFor(asked.Get("merge"), everybody)
	case asked.Get("hidden") == "1":
		view.ShowingHidden = true
		view.Cards = cardsFor(everybody, true)
	default:
		view.Cards = cardsFor(everybody, false)
		view.Suggestions, err = s.suggestedPairs()
	}
	return view, err
}

func (s *Server) suggestedPairs() ([]suggestedPair, error) {
	suggestions, err := s.recognition.Suggestions()
	if err != nil {
		return nil, err
	}
	pairs := make([]suggestedPair, 0, len(suggestions))
	for _, suggestion := range suggestions {
		pairs = append(pairs, pairFor(suggestion))
	}
	return pairs, nil
}

func (s *Server) handlePersonCover(w http.ResponseWriter, r *http.Request) {
	id, err := personID(r.PathValue("id"))
	if err != nil {
		s.servePlaceholder(w, r, http.StatusNotFound)
		return
	}
	cover, err := s.recognition.Cover(r.Context(), id)
	switch {
	case r.Context().Err() != nil:
	case errors.Is(err, recognition.ErrNoSuchPerson), errors.Is(err, recognition.ErrNoCover):
		s.servePlaceholder(w, r, http.StatusNotFound)
	case err != nil:
		log.Printf("web: a person's cover: %v", err)
		s.servePlaceholder(w, r, http.StatusInternalServerError)
	default:
		writeJPEG(w, cover.JPEG, personCoverCacheSeconds)
	}
}

// Notices are sentences of ours. A name never goes into an address, which ends up in the
// browser's history and in a proxy's log.
func redirectToPeople(w http.ResponseWriter, r *http.Request, notice string) {
	query := url.Values{"notice": {notice}}
	http.Redirect(w, r, "/people?"+query.Encode(), http.StatusSeeOther)
}

func redirectToPerson(w http.ResponseWriter, r *http.Request, id int64, notice string) {
	query := url.Values{"person": {strconv.FormatInt(id, 10)}, "notice": {notice}}
	http.Redirect(w, r, "/photos?"+query.Encode(), http.StatusSeeOther)
}

func (s *Server) handlePersonName(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	notice := "Name saved."
	if strings.TrimSpace(name) == "" {
		notice = "Name taken away."
	}
	s.changePerson(w, r, recognition.PersonChange{Name: &name}, notice)
}

func (s *Server) handlePersonHidden(w http.ResponseWriter, r *http.Request) {
	hidden, err := strconv.ParseBool(r.PostFormValue("hidden"))
	if err != nil {
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	notice := "Shown on the People page again."
	if hidden {
		notice = "Hidden: left off the People page and out of the suggestions."
	}
	s.changePerson(w, r, recognition.PersonChange{Hidden: &hidden}, notice)
}

func (s *Server) changePerson(w http.ResponseWriter, r *http.Request, change recognition.PersonChange, notice string) {
	id, err := personID(r.PathValue("id"))
	if err == nil {
		_, err = s.recognition.UpdatePerson(id, change)
	}
	if err != nil {
		failPersonPage(w, err)
		return
	}
	redirectToPerson(w, r, id, notice)
}

func (s *Server) handlePeopleMerge(w http.ResponseWriter, r *http.Request) {
	into, intoErr := personID(r.PostFormValue("into"))
	other, otherErr := personID(r.PostFormValue("other"))
	err := errors.Join(intoErr, otherErr)
	if err == nil {
		_, err = s.recognition.Merge(into, other)
	}
	switch {
	case err != nil:
		failPersonPage(w, err)
	case r.PostFormValue("from") == fromSuggestions:
		redirectToPeople(w, r, "The two are one person now.")
	default:
		redirectToPerson(w, r, into, "The two are one person now.")
	}
}

func (s *Server) handlePeopleKeepApart(w http.ResponseWriter, r *http.Request) {
	a, aErr := personID(r.PostFormValue("a"))
	b, bErr := personID(r.PostFormValue("b"))
	err := errors.Join(aErr, bErr)
	if err == nil {
		err = s.recognition.KeepApart(a, b)
	}
	if err != nil {
		failPersonPage(w, err)
		return
	}
	redirectToPeople(w, r, "Kept as two people. gpb will not ask about them again.")
}

func (s *Server) handlePersonRemovePhotos(w http.ResponseWriter, r *http.Request) {
	person, err := s.personNamed(r.PathValue("id"))
	if err != nil {
		failPersonPage(w, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	keys := r.PostForm[pickedKeyField]
	switch {
	case len(keys) == 0:
		query := url.Values{
			"person": {strconv.FormatInt(person.ID, 10)}, "pick": {"1"},
			"notice": {"Nothing was ticked."},
		}
		http.Redirect(w, r, "/photos?"+query.Encode(), http.StatusSeeOther)
		return
	case len(keys) > maxKeysPerRequest:
		http.Error(w, "too many items in one request", http.StatusRequestEntityTooLarge)
		return
	}
	if err := s.recognition.RemovePhotos(person.ID, keys); err != nil {
		failPersonPage(w, err)
		return
	}
	switch _, err := s.recognition.Person(person.ID); {
	case errors.Is(err, recognition.ErrNoSuchPerson):
		redirectToPeople(w, r, "Those were all of their photos, so there is nobody left to show.")
	case err != nil:
		failPersonPage(w, err)
	default:
		redirectToPerson(w, r, person.ID, quantity(len(keys), "photo")+" taken away from this person.")
	}
}
