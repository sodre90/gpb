package web

import (
	"net/http"
	"net/url"
	"strconv"

	"gpb/internal/store"
)

// photosQuery is what the Photos page is narrowed by, as its address says it: a place, a kind,
// both or neither. Every link the page draws comes from here, so that choosing one of them never
// drops the other.
type photosQuery struct {
	Place string
	Kind  store.MediaKind
}

func photosQueryFrom(r *http.Request) photosQuery {
	return photosQuery{Place: placeQuery(r), Kind: mediaKind(r)}
}

// mediaKind reads the kind asked for, and takes anything it does not know for both.
func mediaKind(r *http.Request) store.MediaKind {
	switch kind := store.MediaKind(r.URL.Query().Get("kind")); kind {
	case store.KindPhoto, store.KindVideo:
		return kind
	default:
		return ""
	}
}

func (q photosQuery) values() url.Values {
	values := url.Values{}
	if q.Place != "" {
		values.Set("place", q.Place)
	}
	if q.Kind != "" {
		values.Set("kind", string(q.Kind))
	}
	return values
}

func (q photosQuery) link() string { return withQuery("/photos", q.values()) }

func (q photosQuery) cellsLink() string { return withQuery("/photos/cells", q.values()) }

func (q photosQuery) PageLink(page int) string {
	values := q.values()
	values.Set("page", strconv.Itoa(page))
	return withQuery("/photos", values)
}

// EverywhereLink lets go of the place and keeps the kind.
func (q photosQuery) EverywhereLink() string { return photosQuery{Kind: q.Kind}.link() }

// Noun is what the page calls one of the things it is showing.
func (q photosQuery) Noun() string {
	if q.Kind == "" {
		return "item"
	}
	return string(q.Kind)
}

type kindChoice struct {
	Label  string
	Link   string
	Chosen bool
}

func (q photosQuery) KindChoices() []kindChoice {
	choice := func(label string, kind store.MediaKind) kindChoice {
		return kindChoice{Label: label, Link: photosQuery{Place: q.Place, Kind: kind}.link(), Chosen: q.Kind == kind}
	}
	return []kindChoice{choice("All", ""), choice("Photos", store.KindPhoto), choice("Videos", store.KindVideo)}
}

func withQuery(path string, values url.Values) string {
	if len(values) == 0 {
		return path
	}
	return path + "?" + values.Encode()
}
