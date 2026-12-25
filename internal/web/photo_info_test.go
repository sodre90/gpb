package web

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpb/internal/store"
)

func infoPath(key string) string { return "/api/v1/photos/" + key + "/info" }

// faceIn adds one face to a photo without saying that the photo was looked at.
func (w *recognitionWorld) faceIn(key string, person int64) {
	w.t.Helper()
	w.edit(func(edit *store.FaceEdit) error {
		_, err := edit.AddFace(store.Face{MediaKey: key, Person: person, Score: 0.9,
			Box:    store.Box{X0: 0.25, Y0: 0.25, X1: 0.75, Y1: 0.75},
			Vector: axes(faceVectorWidth, map[int]int8{nobodyLook: 127})})
		return err
	})
}

func (w *recognitionWorld) lookedAt(key, model string, readable bool) {
	w.t.Helper()
	w.edit(func(edit *store.FaceEdit) error {
		return edit.RecordScan(key, model, readable, newestInTheWorld)
	})
}

func (w *recognitionWorld) edit(change func(*store.FaceEdit) error) {
	w.t.Helper()
	if err := w.server.store.EditFaces(change); err != nil {
		w.t.Fatal(err)
	}
}

func (w *recognitionWorld) hide(person int64) {
	w.t.Helper()
	hidden := true
	if err := w.server.store.ChangePerson(person, store.PersonChange{Hidden: &hidden}); err != nil {
		w.t.Fatal(err)
	}
}

func peopleIDs(answer map[string]any) []int64 {
	ids := []int64{}
	for _, person := range answer["people"].([]any) {
		ids = append(ids, int64(person.(map[string]any)["id"].(float64)))
	}
	return ids
}

func TestThePhotoInfoAnswerExactly(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one")
	w.personIn("Ada", map[int]int8{adasLook: 127}, "one")

	recorder := w.api(http.MethodGet, infoPath("one"), nil)

	want := `{"description_state":"off","people":[{"id":1,"name":"Ada","photos":1,"hidden":false,"cover_url":"/people/1/cover?v=1"}],"people_state":"done"}`
	if got := strings.TrimSpace(recorder.Body.String()); recorder.Code != http.StatusOK || got != want {
		t.Errorf("returned %d\n%s\nwant\n%s", recorder.Code, got, want)
	}
	if cached := recorder.Header().Get("Cache-Control"); cached != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cached)
	}
}

func TestThePhotoInfoListsThePeopleInItAsThePeoplePageOrdersThem(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	unnamedOnce := w.personIn("", map[int]int8{nobodyLook: 127}, "one")
	zoe := w.personIn("Zoe", map[int]int8{beasLook: 127}, "one")
	bea := w.personIn("Bea", map[int]int8{beasLook: 127}, "one")
	unnamedOften := w.personIn("", map[int]int8{nobodyLook: 127}, "one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one", "one", "two")
	hidden := w.personIn("Hidden", map[int]int8{adasLook: 127}, "one", "two", "three")
	w.hide(hidden)
	w.personIn("Elsewhere", map[int]int8{adasLook: 127}, "two")
	w.faceIn("one", 0)

	answer := w.apiObject(http.MethodGet, infoPath("one"), nil)

	wantFields(t, "the answer", answer, "description_state", "people", "people_state")
	want := []int64{ada, zoe, bea, unnamedOften, unnamedOnce}
	if got := peopleIDs(answer); !slices.Equal(got, want) {
		t.Errorf("the people in one are %v, want %v: named first, then most photos, then id", got, want)
	}
	listed := w.apiObject(http.MethodGet, "/api/v1/people", nil)["people"].([]any)
	inPageOrder := []int64{}
	for _, person := range listed {
		id := int64(person.(map[string]any)["id"].(float64))
		if slices.Contains(want, id) {
			inPageOrder = append(inPageOrder, id)
		}
	}
	if !slices.Equal(inPageOrder, want) {
		t.Errorf("the People page has them as %v and the photo as %v", inPageOrder, want)
	}
	nameless := answer["people"].([]any)[3].(map[string]any)
	wantFields(t, "an unnamed person", nameless, "id", "name", "photos", "hidden", "cover_url")
	if nameless["name"] != "" || nameless["photos"] != 3.0 {
		t.Errorf("the unnamed one is %v", nameless)
	}
}

func TestThePhotoInfoSaysHowFarLookingForPeopleHasGot(t *testing.T) {
	for name, expected := range map[string]struct {
		settings []worldSetting
		arrange  func(w *recognitionWorld)
		state    string
		people   int
	}{
		"looked at, nobody there": {
			arrange: func(w *recognitionWorld) { w.lookedAt("one", faceModelInTests, true) }, state: "done"},
		"looked at, could not be read": {
			arrange: func(w *recognitionWorld) { w.lookedAt("one", faceModelInTests, false) }, state: "done"},
		"looked at under another model": {
			arrange: func(w *recognitionWorld) { w.lookedAt("one", "another", true) }, state: "done"},
		"not looked at": {
			arrange: func(w *recognitionWorld) {}, state: "waiting"},
		"looked at for search only": {
			arrange: func(w *recognitionWorld) { w.seen("one", map[int]int8{dogAxis: 127}) }, state: "waiting"},
		"no face service": {
			settings: []worldSetting{searchOnly}, arrange: func(w *recognitionWorld) {}, state: "off"},
		"scanning stopped": {
			arrange: func(w *recognitionWorld) {
				if err := w.server.store.DeleteAllFaces(true); err != nil {
					w.t.Fatal(err)
				}
			}, state: "off"},
		"looked at before faces were switched off": {
			settings: []worldSetting{bothOff},
			arrange: func(w *recognitionWorld) {
				w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
			}, state: "done", people: 1},
		"a face found earlier and no service now": {
			settings: []worldSetting{bothOff},
			arrange: func(w *recognitionWorld) {
				w.faceIn("one", w.personIn("Ada", map[int]int8{adasLook: 127}, "two"))
			}, state: "off", people: 1},
		"a face found earlier and still to be looked at": {
			arrange: func(w *recognitionWorld) {
				w.faceIn("one", w.personIn("Ada", map[int]int8{adasLook: 127}, "two"))
			}, state: "waiting", people: 1},
	} {
		w := newRecognitionWorld(t, expected.settings...)
		w.backUp("one", "two")
		expected.arrange(w)

		answer := w.apiObject(http.MethodGet, infoPath("one"), nil)

		if answer["people_state"] != expected.state {
			t.Errorf("%s: people_state = %v, want %s", name, answer["people_state"], expected.state)
		}
		people, listed := answer["people"].([]any)
		if !listed || len(people) != expected.people {
			t.Errorf("%s: people = %#v, want a list of %d", name, answer["people"], expected.people)
		}
	}
}

func TestThePhotoInfoPromisesNothingAboutAPhotoThatIsNotBackedUp(t *testing.T) {
	w := newRecognitionWorld(t)
	listed := store.MediaItem{MediaKey: "listed", Filename: "listed.jpg", CapturedAt: newestInTheWorld}
	if err := w.server.store.UpsertItem(listed, newestInTheWorld); err != nil {
		t.Fatal(err)
	}

	if state := w.apiObject(http.MethodGet, infoPath("listed"), nil)["people_state"]; state != "off" {
		t.Errorf("people_state = %v, want off: only what is on disk is looked at", state)
	}
}

func TestThePhotoInfoRefusals(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two")
	w.personIn("Ada", map[int]int8{adasLook: 127}, "one")

	wantAPIError(t, w, http.MethodGet, infoPath("nothing"), nil, http.StatusNotFound)
	if err := w.server.store.Forget("one"); err != nil {
		t.Fatal(err)
	}
	wantAPIError(t, w, http.MethodGet, infoPath("one"), nil, http.StatusNotFound)
	if cached := w.api(http.MethodGet, infoPath("one"), nil).Header().Get("Cache-Control"); cached != "no-store" {
		t.Errorf("a 404 has Cache-Control = %q, want no-store", cached)
	}

	if code := apiRequest(w.handler, http.MethodGet, infoPath("two"), "", nil, "").Code; code != http.StatusUnauthorized {
		t.Errorf("without a session the answer is %d, want 401", code)
	}
	if code := get(w.handler, infoPath("two"), w.cookie).Code; code != http.StatusOK {
		t.Errorf("with the web cookie the answer is %d, want 200", code)
	}
}
