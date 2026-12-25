package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gpb/internal/config"
	"gpb/internal/recognition"
	"gpb/internal/store"
)

const (
	adasLook   = 1
	beasLook   = 2
	nobodyLook = 3
)

func personPage(id int64) string { return "/photos?person=" + strconv.FormatInt(id, 10) }

func number(id int64) string { return strconv.FormatInt(id, 10) }

func wantAll(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %q; it says:\n%s", want, readable(body))
		}
	}
}

func wantNone(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, text := range unwanted {
		if strings.Contains(body, text) {
			t.Errorf("the page holds %q and should not; it says:\n%s", text, readable(body))
		}
	}
}

// readable is the part of a page under its heading, with the blank lines templates leave taken out.
func readable(body string) string {
	_, main, found := strings.Cut(body, `<main id="main">`)
	if !found {
		return body
	}
	main, _, _ = strings.Cut(main, "</main>")
	var lines []string
	for line := range strings.Lines(main) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// sentences is the page as it reads: unescaped, and every run of space one space.
func sentences(body string) string {
	return strings.Join(strings.Fields(html.UnescapeString(body)), " ")
}

func TestWithBothServicesOffThePagesOfferNeitherSearchNorPeople(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	seedLooseItem(t, server, "AF1QipA", newestInTheWorld)

	photos := get(handler, "/photos?find=dog", cookie).Body.String()
	wantAll(t, photos, `data-key="AF1QipA"`, "newest first", `data-cells="/photos/cells"`)
	wantNone(t, photos, `name="find"`, `class="place-field"`, `href="/people"`, "people-head", "closest to")

	status := get(handler, "/api/v1/status", cookie).Body.String()
	wantAll(t, status, `"recognition":{"faces":false,"search":false}`)

	people := get(handler, "/people", cookie)
	if people.Code != http.StatusOK {
		t.Fatalf("GET /people returned %d, want 200", people.Code)
	}
	wantAll(t, sentences(people.Body.String()), "Looking for faces is switched off. Give gpb the address")
}

// Nil is what most tests and no daemon hand in, and it has to mean the same as both off.
func TestAServerHandedNoRecognitionHasBothOff(t *testing.T) {
	server, _ := testServer(t)
	if server.recognition.SearchEnabled() {
		t.Error("search is on with nothing handed in")
	}
	if offered, err := server.recognition.FacesAvailable(); err != nil || offered {
		t.Errorf("faces are offered with nothing handed in: %v %v", offered, err)
	}
}

func TestAPersonWhoIsNotThereIsNeverTheWholeLibrary(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")

	for _, asked := range []string{"0", "-1", "abc", "", "999", "1.5", number(ada) + "x"} {
		for _, path := range []string{
			"/photos?person=" + asked,
			"/photos/cells?person=" + asked,
			"/photos?find=dog&person=" + asked,
			"/api/v1/photos?person=" + asked,
			"/api/v1/photos/search?find=dog&person=" + asked,
		} {
			recorder := w.get(path)
			if recorder.Code != http.StatusNotFound {
				t.Errorf("GET %s returned %d, want 404", path, recorder.Code)
			}
			wantNone(t, recorder.Body.String(), `"media_key"`, `data-key=`)
		}
	}

	for _, path := range []string{"/people?merge=999", "/people?merge=", "/people/999/cover", "/people/abc/cover"} {
		if code := w.get(path).Code; code != http.StatusNotFound {
			t.Errorf("GET %s returned %d, want 404", path, code)
		}
	}
	posts := []struct {
		path string
		form url.Values
	}{
		{"/people/999/name", url.Values{"name": {"Someone"}}},
		{"/people/0/name", url.Values{"name": {"Someone"}}},
		{"/people/999/hidden", url.Values{"hidden": {"1"}}},
		{"/people/999/remove-photos", url.Values{"media_key": {"one"}}},
		{"/people/merge", url.Values{"into": {number(ada)}, "other": {"999"}}},
		{"/people/merge", url.Values{"into": {"999"}, "other": {number(ada)}}},
		{"/people/merge", url.Values{"other": {number(ada)}}},
		{"/people/keep-apart", url.Values{"a": {number(ada)}, "b": {"999"}}},
	}
	for _, post := range posts {
		if code := postForm(w.handler, post.path, post.form, w.cookie).Code; code != http.StatusNotFound {
			t.Errorf("POST %s %v returned %d, want 404", post.path, post.form, code)
		}
	}
	if people, _ := w.server.store.People(true); len(people) != 1 || people[0].Name != "Ada" || people[0].Photos != 1 {
		t.Errorf("a refused request changed somebody: %+v", people)
	}
}

// three pictures that a phrase can tell apart, listed newest first: a cat, a dog on a beach, a dog.
func searchableWorld(t *testing.T, settings ...worldSetting) *recognitionWorld {
	t.Helper()
	w := newRecognitionWorld(t, settings...)
	w.backUp("cat", "beachdog", "dog", "unseen")
	w.seen("cat", map[int]int8{otherAxis: 127})
	w.seen("beachdog", map[int]int8{dogAxis: 90, beachAxis: 90})
	w.seen("dog", map[int]int8{dogAxis: 127})
	return w
}

func TestTheWordsFindThePicturesBestFirst(t *testing.T) {
	w := searchableWorld(t)

	body := w.page("/photos?find=dog")

	if got, want := keysInOrder(body), []string{"dog", "beachdog", "cat"}; !slices.Equal(got, want) {
		t.Errorf("the grid holds %v, want %v: the closest first and not the newest", got, want)
	}
	wantNone(t, body, "data-cells", "data-months", `class="pager"`, "newest first")
	wantAll(t, sentences(body),
		"3 items closest to “dog”, best first.",
		"Search covers 3 of 4 backed-up files so far.",
		`value="dog" placeholder="a dog on a beach"`)
}

func TestNothingLookedAtYetSaysSo(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one")

	body := w.page("/photos?find=dog")

	wantAll(t, sentences(body), "Nothing has been looked at yet, so there is nothing to search.")
	wantNone(t, body, `data-key=`, "closest to", `class="empty"`)
}

func TestASearchServiceThatDoesNotAnswerLeavesThePageUsable(t *testing.T) {
	w := searchableWorld(t)
	w.search.breakDown()

	body := w.page("/photos?find=dog&kind=photo")

	wantAll(t, sentences(body), "The search service did not answer, so nothing could be searched just now.",
		`href="/photos?kind=photo"`, `name="find"`, `class="kinds"`)
	wantNone(t, body, `data-key=`, w.search.URL, testSearchKey)
	if got := keysInOrder(w.page("/photos")); len(got) != 4 {
		t.Errorf("without the words the page holds %v, want all four", got)
	}
}

func TestChoosingOneNarrowingNeverDropsAnother(t *testing.T) {
	w := searchableWorld(t)
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "dog", "beachdog")

	body := w.page("/photos?find=dog&kind=photo&person=" + number(ada))

	narrowed := "find=dog&amp;kind=photo&amp;person=" + number(ada)
	wantAll(t, body,
		`href="/photos?`+narrowed+`" aria-current="true">Photos`,
		`href="/photos?find=dog&amp;kind=video&amp;person=`+number(ada)+`">Videos`,
		`href="/photos?find=dog&amp;person=`+number(ada)+`">All`,
		`<input type="hidden" name="kind" value="photo">`,
		`<input type="hidden" name="person" value="`+number(ada)+`">`,
		`href="/photos?kind=photo&amp;person=`+number(ada)+`">Anything`)
	if got, want := keysInOrder(body), []string{"dog", "beachdog"}; !slices.Equal(got, want) {
		t.Errorf("the search among Ada's photos holds %v, want %v", got, want)
	}
	wantAll(t, sentences(body), "2 photos closest to “dog” with Ada, best first.")
}

func TestASearchThatTheRestLeavesNothingOfSaysSo(t *testing.T) {
	w := searchableWorld(t)

	body := w.page("/photos?find=dog&kind=video")

	wantAll(t, sentences(body), "Search found no video to show.")
}

func TestAPersonsPageUsesTheOrdinaryTimeline(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "three", "one")

	body := w.page(personPage(ada))

	if got, want := keysInOrder(body), []string{"one", "three"}; !slices.Equal(got, want) {
		t.Errorf("Ada's photos are %v, want %v, newest first", got, want)
	}
	wantAll(t, body, `data-cells="/photos/cells?person=`+number(ada)+`"`, `data-total="2"`,
		`value="Ada" maxlength="100"`, `href="/people?merge=`+number(ada)+`"`,
		`href="/photos?person=`+number(ada)+`&amp;pick=1">Not this person`,
		`src="/people/`+number(ada)+`/cover?v=`)
	wantAll(t, sentences(body), "2 items · newest first.", `name="hidden" value="1">`)
	wantNone(t, body, "backed up ·", `name="media_key"`)

	window := w.page("/photos/cells?person=" + number(ada) + "&offset=0&limit=10")
	if got, want := keysInOrder(window), []string{"one", "three"}; !slices.Equal(got, want) {
		t.Errorf("a window of Ada's photos holds %v, want %v", got, want)
	}
}

func TestSayingAPhotoIsNotThem(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three", "four")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one", "two", "three")

	picking := w.page(personPage(ada) + "&pick=1")
	wantAll(t, picking, `action="/people/`+number(ada)+`/remove-photos"`, `name="media_key" value="two"`,
		`class="grid grid-picking"`, `review.js`, `href="/photos?person=`+number(ada)+`">Done picking`)
	wantNone(t, picking, "data-cells")

	removing := "/people/" + number(ada) + "/remove-photos"
	nothing := postForm(w.handler, removing, url.Values{}, w.cookie)
	if to := nothing.Header().Get("Location"); !strings.Contains(to, "pick=1") || !strings.Contains(to, "Nothing+was+ticked") {
		t.Errorf("ticking nothing leads to %q", to)
	}

	tooMany := url.Values{}
	for i := range maxKeysPerRequest + 1 {
		tooMany.Add("media_key", number(int64(i)))
	}
	if code := postForm(w.handler, removing, tooMany, w.cookie).Code; code != http.StatusRequestEntityTooLarge {
		t.Errorf("%d ticks returned %d, want 413", maxKeysPerRequest+1, code)
	}

	removed := postForm(w.handler, removing, url.Values{"media_key": {"two"}}, w.cookie)
	wantRedirect(t, removed, personPage(ada))
	if got, want := keysInOrder(w.page(personPage(ada))), []string{"one", "three"}; !slices.Equal(got, want) {
		t.Errorf("after taking one away Ada's photos are %v, want %v", got, want)
	}

	emptied := postForm(w.handler, removing, url.Values{"media_key": {"one", "three"}}, w.cookie)
	wantRedirect(t, emptied, "/people")
	if code := w.get(personPage(ada)).Code; code != http.StatusNotFound {
		t.Errorf("somebody in no photo still has a page: %d", code)
	}
}

// wantRedirect checks where an action leads, and that it says something on arriving.
func wantRedirect(t *testing.T, recorder *httptest.ResponseRecorder, want string) {
	t.Helper()
	to, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil || recorder.Code != http.StatusSeeOther {
		t.Fatalf("returned %d to %v: %s", recorder.Code, to, recorder.Body.String())
	}
	query := to.Query()
	if query.Get("notice") == "" {
		t.Errorf("the redirect to %s says nothing", to.Path)
	}
	query.Del("notice")
	if got := withQuery(to.Path, query); got != want {
		t.Errorf("the redirect leads to %s, want %s", got, want)
	}
}

func TestNamingAndHidingAPerson(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two")
	someone := w.personIn("", map[int]int8{adasLook: 127}, "one")
	w.personIn("Bea", map[int]int8{beasLook: 127}, "two")
	naming := "/people/" + number(someone) + "/name"

	named := postForm(w.handler, naming, url.Values{"name": {"  Ada Zsófia  "}}, w.cookie)
	wantRedirect(t, named, personPage(someone))
	if to := named.Header().Get("Location"); strings.Contains(to, "Ada") {
		t.Errorf("a name went into an address: %q", to)
	}
	wantAll(t, w.page(personPage(someone)), `value="Ada Zsófia"`)

	tooLong := postForm(w.handler, naming, url.Values{"name": {strings.Repeat("a", 101)}}, w.cookie)
	if tooLong.Code != http.StatusBadRequest {
		t.Errorf("a name of 101 characters returned %d, want 400", tooLong.Code)
	}

	postForm(w.handler, naming, url.Values{"name": {""}}, w.cookie)
	wantAll(t, w.page(personPage(someone)), "Someone without a name")

	hiding := "/people/" + number(someone) + "/hidden"
	wantRedirect(t, postForm(w.handler, hiding, url.Values{"hidden": {"1"}}, w.cookie), personPage(someone))
	people := w.page("/people")
	wantNone(t, people, `href="/photos?person=`+number(someone)+`"`)
	wantAll(t, people, `href="/people?hidden=1">Show the hidden (1)`)
	hidden := w.page("/people?hidden=1")
	wantAll(t, hidden, `href="/photos?person=`+number(someone)+`"`)
	wantNone(t, hidden, "Bea")
	wantAll(t, w.page(personPage(someone)), "hidden from the People page", "Show again")

	postForm(w.handler, hiding, url.Values{"hidden": {"0"}}, w.cookie)
	wantAll(t, w.page("/people"), `href="/photos?person=`+number(someone)+`"`)
	if code := postForm(w.handler, hiding, url.Values{"hidden": {"maybe"}}, w.cookie).Code; code != http.StatusBadRequest {
		t.Errorf("hidden=maybe returned %d, want 400", code)
	}
}

func TestThePeoplePageLeadsWithTheNamedAndShowsCovers(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three", "four")
	unnamed := w.personIn("", map[int]int8{adasLook: 127}, "one", "two", "three")
	bea := w.personIn("Bea", map[int]int8{beasLook: 127}, "four")

	body := w.page("/people")

	first, second := strings.Index(body, `href="/photos?person=`+number(bea)+`"`),
		strings.Index(body, `href="/photos?person=`+number(unnamed)+`"`)
	if first < 0 || second < 0 || first > second {
		t.Errorf("the named one does not come first:\n%s", readable(body))
	}
	wantAll(t, sentences(body), "Someone without a name", "3 photos", "1 photo", `src="/people/`+number(bea)+`/cover?v=`)
}

func TestACoverIsAPrivateJPEGKeptForAnHourAtMost(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "gone")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	lost := w.personIn("Lost", map[int]int8{beasLook: 127}, "gone")
	if err := os.WriteFile(filepath.Join(w.server.cfg.PoolDir(), "gone.jpg"), []byte("not a picture"), 0o600); err != nil {
		t.Fatal(err)
	}

	cover := w.get("/people/" + number(ada) + "/cover?v=1")
	if cover.Code != http.StatusOK || cover.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("the cover returned %d %q", cover.Code, cover.Header().Get("Content-Type"))
	}
	if got := cover.Header().Get("Cache-Control"); got != "private, max-age=3600" {
		t.Errorf("Cache-Control = %q, want private, max-age=3600", got)
	}

	missing := w.get("/people/" + number(lost) + "/cover")
	if missing.Code != http.StatusNotFound || missing.Header().Get("Content-Type") != "image/svg+xml" ||
		missing.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a person with no cover to cut returned %d %v", missing.Code, missing.Header())
	}

	anonymous := get(w.handler, "/people/"+number(ada)+"/cover", nil)
	if anonymous.Code != http.StatusSeeOther || anonymous.Header().Get("Content-Type") == "image/jpeg" {
		t.Errorf("a cover without a session returned %d", anonymous.Code)
	}
	bearer := apiRequest(w.handler, http.MethodGet, "/people/"+number(ada)+"/cover", w.cookie.Value, nil, "")
	if bearer.Code != http.StatusOK {
		t.Errorf("the app's token got %d for a cover, want 200", bearer.Code)
	}
}

// twoAlike are two people whose faces are close enough to be suggested as one.
func twoAlike(t *testing.T, first, second string) (w *recognitionWorld, a, b int64) {
	t.Helper()
	w = newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	a = w.personIn(first, map[int]int8{adasLook: 127}, "one")
	b = w.personIn(second, map[int]int8{adasLook: 120, beasLook: 40}, "two", "three")
	return w, a, b
}

func TestYesKeepsTheNamedOne(t *testing.T) {
	w, named, inMore := twoAlike(t, "Ada", "")

	body := w.page("/people")
	wantAll(t, sentences(body), "Are these the same person?",
		`name="into" value="`+number(named)+`"> <input type="hidden" name="other" value="`+number(inMore)+`">`)
	wantNone(t, body, "Saying yes keeps")

	merged := postForm(w.handler, "/people/merge",
		url.Values{"into": {number(named)}, "other": {number(inMore)}, "from": {"suggestions"}}, w.cookie)
	wantRedirect(t, merged, "/people")
	wantAll(t, sentences(w.page(personPage(named))), "3 items · newest first.", `value="Ada"`)
}

func TestYesKeepsTheOneInMorePhotosWhenNeitherOrBothAreNamed(t *testing.T) {
	w, fewer, more := twoAlike(t, "", "")
	wantAll(t, sentences(w.page("/people")),
		`name="into" value="`+number(more)+`"> <input type="hidden" name="other" value="`+number(fewer)+`">`)

	w, fewer, more = twoAlike(t, "Ada", "Bea")
	body := sentences(w.page("/people"))
	wantAll(t, body, `name="into" value="`+number(more)+`"> <input type="hidden" name="other" value="`+number(fewer)+`">`,
		"Saying yes keeps the name “Bea” and drops “Ada”.")
}

func TestNoKeepsThemApartForGood(t *testing.T) {
	w, a, b := twoAlike(t, "Ada", "")

	kept := postForm(w.handler, "/people/keep-apart", url.Values{"a": {number(a)}, "b": {number(b)}}, w.cookie)

	wantRedirect(t, kept, "/people")
	body := w.page("/people")
	wantNone(t, body, "Are these the same person?")
	wantAll(t, body, `href="/photos?person=`+number(a)+`"`, `href="/photos?person=`+number(b)+`"`)
}

func TestMergeIntoSaysWhichNameIsLost(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	bea := w.personIn("Bea", map[int]int8{beasLook: 127}, "two")
	someone := w.personIn("", map[int]int8{nobodyLook: 127}, "three")

	body := sentences(w.page("/people?merge=" + number(ada)))

	wantAll(t, body, "Who is Ada?", `name="other" value="`+number(ada)+`"`, `name="into" value="`+number(bea)+`"`,
		`name="into" value="`+number(someone)+`"`)
	wantNone(t, body, `name="into" value="`+number(ada)+`"`)
	if got := strings.Count(body, "Drops the name “Ada”"); got != 1 {
		t.Errorf("the page warns %d times that the name is lost, want once, on Bea", got)
	}

	merged := postForm(w.handler, "/people/merge", url.Values{"into": {number(someone)}, "other": {number(ada)}}, w.cookie)
	wantRedirect(t, merged, personPage(someone))
	wantAll(t, w.page(personPage(someone)), `value="Ada"`)

	same := postForm(w.handler, "/people/merge", url.Values{"into": {number(bea)}, "other": {number(bea)}}, w.cookie)
	if same.Code != http.StatusBadRequest {
		t.Errorf("merging somebody with themselves returned %d, want 400", same.Code)
	}
}

func TestTheNavigationLeadsToPeopleOnlyWhenThereIsSomethingThere(t *testing.T) {
	links := func(body string) int { return strings.Count(body, `href="/people"`) }

	on := newRecognitionWorld(t)
	if got := links(on.page("/runs")); got != 2 {
		t.Errorf("with faces on there are %d links to People, want one in the top bar and one in More", got)
	}
	wantAll(t, on.page("/live/nav?on=/people"), `href="/people" aria-current="page"`)

	off := newRecognitionWorld(t, bothOff)
	if got := links(off.page("/runs")); got != 0 {
		t.Errorf("with faces off and nobody stored there are %d links to People", got)
	}

	stored := newRecognitionWorld(t, bothOff)
	stored.backUp("one")
	stored.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	if got := links(stored.page("/runs")); got != 2 {
		t.Errorf("with people stored there are %d links to People, want two", got)
	}
}

func TestThePeoplePageSaysWhatIsGoingOn(t *testing.T) {
	t.Run("switched off, with people kept", func(t *testing.T) {
		w := newRecognitionWorld(t, bothOff)
		w.backUp("one")
		w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
		wantAll(t, sentences(w.page("/people")),
			"Looking for faces is switched off, so no new photos are looked at.", ">Ada<")
	})
	t.Run("not started", func(t *testing.T) {
		w := newRecognitionWorld(t)
		w.backUp("one", "two")
		wantAll(t, sentences(w.page("/people")),
			"No backed-up file has been looked at for faces yet; there are 2 to go.",
			"No photo has been looked at for faces yet.")
	})
	t.Run("looked at and nobody grouped", func(t *testing.T) {
		w := newRecognitionWorld(t)
		w.backUp("one", "two")
		if err := w.server.store.EditFaces(func(edit *store.FaceEdit) error {
			return edit.RecordScan("one", faceModelInTests, true, newestInTheWorld)
		}); err != nil {
			t.Fatal(err)
		}
		wantAll(t, sentences(w.page("/people")), "Faces have been looked for in 1 of 2 backed-up files so far.",
			"at least three photos")
	})
	t.Run("stopped", func(t *testing.T) {
		w := newRecognitionWorld(t)
		w.backUp("one")
		if err := w.server.store.DeleteAllFaces(true); err != nil {
			t.Fatal(err)
		}
		body := sentences(w.page("/people"))
		wantAll(t, body, "Looking for faces is stopped", "Start again in Settings", "Nobody is stored.")
		wantNone(t, body, "to go.")
	})
	t.Run("faces from another model", func(t *testing.T) {
		w := newRecognitionWorld(t, func(cfg *config.Config) { cfg.Faces.Model = "antelopev2" })
		w.backUp("one")
		w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
		wantAll(t, sentences(w.page("/people")), "made by another model than antelopev2", "Open Settings", ">Ada<")
	})
	t.Run("the face service does not answer", func(t *testing.T) {
		broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", http.StatusInternalServerError)
		}))
		t.Cleanup(broken.Close)
		w := newRecognitionWorld(t, facesOnly, func(cfg *config.Config) { cfg.Faces.URL = broken.URL })
		w.waitFor(func(status recognition.Status) bool { return status.Faces.Problem != "" })
		body := w.page("/people")
		wantAll(t, sentences(body), "The face service", "gpb will try again in a few minutes.")
		wantNone(t, body, broken.URL)
		settings := w.page("/settings")
		wantAll(t, sentences(settings), `<p class="state bad">The face service`)
		if strings.Count(settings, broken.URL) != 1 {
			t.Error("the address belongs in its field and nowhere else")
		}
	})
}

// A request another site's page makes the browser send carries the session cookie along.
func TestAnotherSiteCannotChangeAnybody(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	bea := w.personIn("Bea", map[int]int8{beasLook: 127}, "two")

	for path, form := range map[string]url.Values{
		"/people/" + number(ada) + "/name":          {"name": {"Eve"}},
		"/people/" + number(ada) + "/hidden":        {"hidden": {"1"}},
		"/people/" + number(ada) + "/remove-photos": {"media_key": {"one"}},
		"/people/merge":                             {"into": {number(ada)}, "other": {number(bea)}},
		"/people/keep-apart":                        {"a": {number(ada)}, "b": {number(bea)}},
		"/settings/faces/delete":                    {"confirm": {"1"}},
		"/settings/faces/start":                     {},
		"/settings/descriptions/delete":             {"confirm": {"1"}},
	} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Sec-Fetch-Site", "cross-site")
		request.AddCookie(w.cookie)
		recorder := httptest.NewRecorder()
		w.handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Errorf("a cross-site POST %s returned %d, want 403", path, recorder.Code)
		}
	}
	people, err := w.server.store.People(true)
	if err != nil || len(people) != 2 || people[0].Name != "Ada" || people[0].Hidden {
		t.Errorf("another site changed somebody: %+v %v", people, err)
	}
}
