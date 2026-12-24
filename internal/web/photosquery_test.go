package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"gpb/internal/store"
)

func seedLooseVideo(t *testing.T, server *Server, key string, capturedAt time.Time) {
	t.Helper()
	item := store.MediaItem{MediaKey: key, Filename: key + ".mp4", CapturedAt: capturedAt, IsVideo: true}
	if err := server.store.UpsertItem(item, time.Now()); err != nil {
		t.Fatalf("seeding %s: %v", key, err)
	}
}

func TestThePhotosPageCanShowOnlyVideos(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	seedLooseItem(t, server, "AF1QipStill", time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC))
	seedLooseVideo(t, server, "AF1QipClip", time.Date(2024, 7, 2, 12, 0, 0, 0, time.UTC))

	body := get(handler, "/photos?kind=video", cookie).Body.String()
	if !strings.Contains(body, `data-key="AF1QipClip"`) || strings.Contains(body, `data-key="AF1QipStill"`) {
		t.Error("the grid does not hold the video alone")
	}
	if !strings.Contains(body, "1 video · newest first") {
		t.Errorf("the page does not count videos: %s", excerpt(body, "newest first"))
	}
	if !strings.Contains(body, `data-cells="/photos/cells?kind=video"`) || !strings.Contains(body, `data-total="1"`) {
		t.Errorf("the timeline is not narrowed with the grid: %s", excerpt(body, "data-cells"))
	}
	if !strings.Contains(body, `<a href="/photos?kind=video" aria-current="true">Videos</a>`) {
		t.Errorf("the filter does not say which kind is showing: %s", excerpt(body, `class="kinds"`))
	}

	window := get(handler, "/photos/cells?kind=video&offset=0&limit=10", cookie).Body.String()
	if !strings.Contains(window, `data-key="AF1QipClip"`) || strings.Contains(window, `data-key="AF1QipStill"`) {
		t.Error("a window of cells does not hold the video alone")
	}

	stills := get(handler, "/photos?kind=photo", cookie).Body.String()
	if !strings.Contains(stills, `data-key="AF1QipStill"`) || strings.Contains(stills, `data-key="AF1QipClip"`) {
		t.Error("the photos filter does not hold the photo alone")
	}
	everything := get(handler, "/photos?kind=hologram", cookie).Body.String()
	if !strings.Contains(everything, `data-key="AF1QipStill"`) || !strings.Contains(everything, `data-key="AF1QipClip"`) {
		t.Error("a kind nobody knows should show everything")
	}
}

func TestThePlaceAndTheKindNarrowThePhotosPageTogether(t *testing.T) {
	server, _ := testServer(t)
	server.places = &atlas{known: map[string]store.Place{"fuerteventura": fuerteventura}}
	handler := server.Handler()
	cookie := login(t, handler)
	seedPlacedPhotos(t, server)
	seedLooseVideo(t, server, "AF1QipSurf", time.Date(2024, 7, 3, 12, 0, 0, 0, time.UTC))
	if err := server.store.MarkLocated([]store.Location{{MediaKey: "AF1QipSurf", Latitude: 28.4, Longitude: -14.0, Known: true}}, time.Now()); err != nil {
		t.Fatalf("recording a location: %v", err)
	}

	body := get(handler, "/photos?place=Fuerteventura&kind=video", cookie).Body.String()
	if !strings.Contains(body, "1 video in <strong>Fuerteventura") || strings.Contains(body, `data-key="AF1QipIsland"`) {
		t.Errorf("the page does not hold the island's video alone: %s", excerpt(body, "in <strong>"))
	}
	for what, want := range map[string]string{
		"the form drops the kind":              `<input type="hidden" name="kind" value="video">`,
		"the kinds drop the place":             `<a href="/photos?kind=photo&amp;place=Fuerteventura">Photos</a>`,
		"All drops the place":                  `<a href="/photos?place=Fuerteventura">All</a>`,
		"letting go of the place drops a kind": `<a href="/photos?kind=video">Everywhere</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s: no %s on the page", what, want)
		}
	}

	unknown := get(handler, "/photos?place=Atlantis&kind=video", cookie).Body.String()
	if !strings.Contains(unknown, `<a href="/photos?kind=video">Everywhere</a>`) {
		t.Error("a place nobody knows loses the kind")
	}
}

func TestThePagerKeepsTheKind(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	newest := time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC)
	for i := range pageSize + 1 {
		seedLooseVideo(t, server, "AF1QipClip"+strings.Repeat("x", i), newest.Add(-time.Duration(i)*time.Hour))
	}
	seedLooseItem(t, server, "AF1QipStill", newest)

	body := get(handler, "/photos?kind=video", cookie).Body.String()
	if !strings.Contains(body, `<a href="/photos?kind=video&amp;page=2">Older page →</a>`) || !strings.Contains(body, "Page 1 of 2") {
		t.Errorf("the pager loses the kind: %s", excerpt(body, "pager"))
	}
}

func TestAFilterWithNothingInItOffersTheWayBack(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	seedLooseItem(t, server, "AF1QipStill", time.Now())

	body := get(handler, "/photos?kind=video", cookie).Body.String()
	if !strings.Contains(body, "No video has been listed yet.") || !strings.Contains(body, `<a href="/photos">All</a>`) {
		t.Errorf("an empty filter leaves no way back: %s", excerpt(body, "listed yet"))
	}
}

func TestTheAPIListsOnlyTheKindAskedFor(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	seedLooseItem(t, server, "AF1QipStill", time.Now())
	seedLooseVideo(t, server, "AF1QipClip", time.Now())

	for kind, want := range map[string][]string{
		"video": {"AF1QipClip"}, "photo": {"AF1QipStill"}, "all": {"AF1QipClip", "AF1QipStill"}, "": {"AF1QipClip", "AF1QipStill"},
	} {
		response := get(handler, "/api/v1/photos?kind="+kind, cookie)
		var listed struct {
			Items []apiItem `json:"items"`
			Total int       `json:"total"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &listed); response.Code != http.StatusOK || err != nil {
			t.Fatalf("kind %q: status %d, %v", kind, response.Code, err)
		}
		if listed.Total != len(want) || len(listed.Items) != len(want) {
			t.Errorf("kind %q lists %d of %d, want %v", kind, len(listed.Items), listed.Total, want)
		}
		for _, item := range listed.Items {
			if kind == "video" && !item.IsVideo || kind == "photo" && item.IsVideo {
				t.Errorf("kind %q lists %s", kind, item.Filename)
			}
		}
	}
}
