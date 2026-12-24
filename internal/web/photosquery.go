package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gpb/internal/store"
)

// photosQuery is what the Photos page is narrowed by, as its address says it: words, a place, a
// kind, a person, any of them together or none. Every link the page draws comes from here, so that
// choosing one of them never drops another.
type photosQuery struct {
	Find   string
	Place  string
	Kind   store.MediaKind
	Person int64
	// Picking shows one person's photos with a box to tick on each, to say who is not in them.
	Picking bool
}

func photosQueryFrom(r *http.Request) photosQuery {
	// Whether the person exists is for the caller to have settled: see personAsked.
	person, _ := personID(r.URL.Query().Get("person"))
	return photosQuery{
		Find:    findQuery(r),
		Place:   placeQuery(r),
		Kind:    mediaKind(r),
		Person:  person,
		Picking: person != 0 && r.URL.Query().Get("pick") == "1",
	}
}

func findQuery(r *http.Request) string {
	return strings.TrimSpace(r.URL.Query().Get("find"))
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
	if q.Find != "" {
		values.Set("find", q.Find)
	}
	if q.Place != "" {
		values.Set("place", q.Place)
	}
	if q.Kind != "" {
		values.Set("kind", string(q.Kind))
	}
	if q.Person != 0 {
		values.Set("person", strconv.FormatInt(q.Person, 10))
	}
	if q.Picking {
		values.Set("pick", "1")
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

// EverywhereLink lets go of the place and keeps the rest.
func (q photosQuery) EverywhereLink() string {
	q.Place = ""
	return q.link()
}

// AnythingLink lets go of the words and keeps the rest.
func (q photosQuery) AnythingLink() string {
	q.Find = ""
	return q.link()
}

func (q photosQuery) PickingLink() string {
	q.Picking = true
	return q.link()
}

func (q photosQuery) DonePickingLink() string {
	q.Picking = false
	return q.link()
}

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
		narrowed := q
		narrowed.Kind = kind
		return kindChoice{Label: label, Link: narrowed.link(), Chosen: q.Kind == kind}
	}
	return []kindChoice{choice("All", ""), choice("Photos", store.KindPhoto), choice("Videos", store.KindVideo)}
}

func withQuery(path string, values url.Values) string {
	if len(values) == 0 {
		return path
	}
	return path + "?" + values.Encode()
}
