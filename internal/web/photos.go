package web

import (
	"log"
	"net/http"

	"gpb/internal/store"
)

// photosView is every photo the account has, in one place. The album pages answer "what is in
// this album"; on a real library most photos are in no album at all — 52,044 of 96,388 rows on
// the deployed box belong to the library walk and the rest are scattered across 181 albums — so
// without this there is no way to look at the collection as a collection.
//
// It deliberately does not pick. Picking is a per-album decision, an item can sit in several
// albums at once, and a tick here could not say which of them it meant.
type photosView struct {
	Items    []itemCell
	Total    int
	Page     int
	Pages    int
	PrevPage int
	NextPage int
	BackedUp int
	Timeline timeline
	Query    photosQuery
	Search   placeSearch
	// Located is how far the sweep reading each file for its place has got. Until it has
	// finished, a search is over part of the library, and the page has to say so.
	Located    store.LocationProgress
	VaultReady bool
}

// PlacedNoun is what the page calls what it found in a place, where "item" would read oddly.
func (v photosView) PlacedNoun() string {
	if v.Query.Kind == store.KindVideo {
		return "video"
	}
	return "photo"
}

func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request) {
	query := photosQueryFrom(r)
	search, where := s.searchFor(r.Context(), query.Place)
	query.Place, where.Kind = search.Query, query.Kind
	view, err := s.photosView(pageNumber(r), query, search, where)
	if err == nil && search.Query != "" && !search.Found() {
		// A name that found nothing narrows the grid to nothing, not to everything.
		view = photosView{Query: query, Search: search, Located: view.Located}
	}
	if err != nil {
		log.Printf("web: building the photo grid: %v", err)
		http.Error(w, "the photos are unavailable", http.StatusInternalServerError)
		return
	}

	data := s.page(r, "Photos")
	view.VaultReady = s.vaultReadyForRequest(r)
	data.Data = view
	render(w, http.StatusOK, "photos", data)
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

	view := photosView{
		Total: total, BackedUp: set.Done,
		Page: page, Pages: pages, PrevPage: page - 1, NextPage: page + 1,
		Items:    make([]itemCell, 0, len(items)),
		Timeline: timeline,
		Query:    query,
		Search:   search,
		Located:  located,
	}
	for _, item := range items {
		view.Items = append(view.Items, cellFor(item, false))
	}
	return view, nil
}
