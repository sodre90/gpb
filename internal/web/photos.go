package web

import (
	"context"
	"errors"
	"log"
	"net/http"

	"gpb/internal/recognition"
	"gpb/internal/store"
)

// pickedKeyField is the form field a ticked photo of a person posts its key under.
const pickedKeyField = "media_key"

// photosView is every photo the account has, in one place. The album pages answer "what is in
// this album"; on a real library most photos are in no album at all — 52,044 of 96,388 rows on
// the deployed box belong to the library walk and the rest are scattered across 181 albums — so
// without this there is no way to look at the collection as a collection.
//
// It deliberately does not pick what to back up. Picking is a per-album decision, an item can sit
// in several albums at once, and a tick here could not say which of them it meant. The one thing
// ticked here is which photos of a person are not of them.
type photosView struct {
	Items    []gridCell
	Total    int
	Page     int
	Pages    int
	PrevPage int
	NextPage int
	BackedUp int
	Timeline timeline
	Query    photosQuery
	Search   placeSearch
	SearchOn bool
	Words    wordSearch
	Person   *personHeader
	// Located is how far the sweep reading each file for its place has got. Until it has
	// finished, a search is over part of the library, and the page has to say so.
	Located    store.LocationProgress
	VaultReady bool
}

// wordSearch is what came of the words typed into What, and how much of the library they could
// have been found in.
type wordSearch struct {
	Unavailable bool
	Indexed     int
	Library     int
	Unreadable  int
}

// personHeader is the top of one person's page.
type personHeader struct {
	ID       int64
	Name     string
	Label    string
	Photos   int
	Hidden   bool
	CoverURL string
}

func headerFor(person *recognition.Person) *personHeader {
	if person == nil {
		return nil
	}
	return &personHeader{
		ID: person.ID, Name: person.Name, Label: personLabel(person.Name),
		Photos: person.Photos, Hidden: person.Hidden, CoverURL: coverURL(*person),
	}
}

// InPhrase is who the person is in the middle of a sentence.
func (h personHeader) InPhrase() string {
	if h.Name == "" {
		return "this person"
	}
	return h.Name
}

// PlacedNoun is what the page calls what it found in a place, where "item" would read oddly.
func (v photosView) PlacedNoun() string {
	if v.Query.Kind == store.KindVideo {
		return "video"
	}
	return "photo"
}

func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request) {
	person, err := s.personAsked(r)
	if err != nil {
		failPersonPage(w, err)
		return
	}
	query := photosQueryFrom(r)
	searchOn := s.recognition.SearchEnabled()
	if !searchOn {
		query.Find = ""
	}
	search, where := s.searchFor(r.Context(), query.Place)
	query.Place, where.Kind, where.Person = search.Query, query.Kind, query.Person

	view, err := s.narrowedPhotos(r.Context(), pageNumber(r), query, search, where)
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, recognition.ErrNoSuchPerson):
		failPersonPage(w, err)
		return
	case err != nil:
		log.Printf("web: building the photo grid: %v", err)
		http.Error(w, "the photos are unavailable", http.StatusInternalServerError)
		return
	}

	data := s.page(r, "Photos")
	view.SearchOn = searchOn
	view.Person = headerFor(person)
	view.VaultReady = s.vaultReadyForRequest(r)
	data.Data = view
	render(w, http.StatusOK, "photos", data)
}

func (s *Server) narrowedPhotos(ctx context.Context, page int, query photosQuery, search placeSearch,
	where store.Where) (photosView, error) {
	switch {
	case search.Query != "" && !search.Found():
		// A name that found nothing narrows the grid to nothing, not to everything.
		located, err := s.store.LocationProgress()
		return photosView{Query: query, Search: search, Located: located}, err
	case query.Find != "":
		return s.closestPhotos(ctx, query, search, where)
	default:
		return s.photosView(page, query, search, where)
	}
}

// closestPhotos is the grid for a description: the closest matches, best first, on one page and
// with no months, which would put them back in the order of time.
func (s *Server) closestPhotos(ctx context.Context, query photosQuery, search placeSearch,
	where store.Where) (photosView, error) {
	view := photosView{Query: query, Search: search, Page: 1, Pages: 1}
	located, err := s.store.LocationProgress()
	if err != nil {
		return photosView{}, err
	}
	view.Located = located

	found, err := s.recognition.Search(ctx, query.Find, where)
	switch {
	case errors.Is(err, recognition.ErrServiceUnavailable):
		log.Printf("web: searching by description: %v", err)
		view.Words.Unavailable = true
		return view, nil
	case err != nil:
		return photosView{}, err
	}
	status, err := s.recognition.Status()
	if err != nil {
		return photosView{}, err
	}
	view.Words = wordSearch{Indexed: found.Indexed, Library: found.Library, Unreadable: status.Search.Unreadable}
	view.Total = len(found.Items)
	view.Items = query.cellsFor(found.Items)
	return view, nil
}

func (q photosQuery) cellsFor(items []store.MediaItem) []gridCell {
	cells := make([]gridCell, 0, len(items))
	for _, item := range items {
		cell := cellFor(item, false)
		if q.Picking {
			cells = append(cells, cell.In(pickedKeyField))
		} else {
			cells = append(cells, cell.Shown())
		}
	}
	return cells
}

func (s *Server) photosView(page int, query photosQuery, search placeSearch, where store.Where) (photosView, error) {
	total, err := s.store.EveryItemCount(where)
	if err != nil {
		return photosView{}, err
	}

	pages := pagesFor(total)
	page = min(max(page, 1), pages)

	items, err := s.store.EveryItemPage(where, (page-1)*pageSize, pageSize)
	if err != nil {
		return photosView{}, err
	}

	set, err := s.store.BackupSet()
	if err != nil {
		return photosView{}, err
	}
	months, err := s.store.EveryItemMonths(where)
	if err != nil {
		return photosView{}, err
	}
	timeline, err := timelineFor(query.cellsLink(), months, total, page)
	if err != nil {
		return photosView{}, err
	}
	located, err := s.store.LocationProgress()
	if err != nil {
		return photosView{}, err
	}

	return photosView{
		Total: total, BackedUp: set.Done,
		Page: page, Pages: pages, PrevPage: page - 1, NextPage: page + 1,
		Items:    query.cellsFor(items),
		Timeline: timeline,
		Query:    query,
		Search:   search,
		Located:  located,
	}, nil
}
