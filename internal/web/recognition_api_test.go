package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpb/internal/store"
)

func fieldsOf(object map[string]any) []string { return slices.Sorted(maps.Keys(object)) }

func wantFields(t *testing.T, what string, object map[string]any, fields ...string) {
	t.Helper()
	slices.Sort(fields)
	if got := fieldsOf(object); !slices.Equal(got, fields) {
		t.Errorf("%s has the fields %v, want %v", what, got, fields)
	}
}

func mediaKeys(t *testing.T, answer map[string]any) []string {
	t.Helper()
	items, listed := answer["items"].([]any)
	if !listed {
		t.Fatalf("items is %T, want a list", answer["items"])
	}
	keys := []string{}
	for _, item := range items {
		keys = append(keys, item.(map[string]any)["media_key"].(string))
	}
	return keys
}

func wantAPIError(t *testing.T, w *recognitionWorld, method, path string, payload any, code int) {
	t.Helper()
	recorder := w.api(method, path, payload)
	var answer map[string]any
	if recorder.Code != code {
		t.Errorf("%s %s returned %d, want %d: %s", method, path, recorder.Code, code, recorder.Body.String())
		return
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer["error"] == "" {
		t.Errorf("%s %s answered %q, want an error sentence", method, path, recorder.Body.String())
	}
	wantFields(t, method+" "+path, answer, "error")
}

func TestTheStatusSaysWhatTheAppMayOffer(t *testing.T) {
	for name, expected := range map[string]struct {
		settings      []worldSetting
		search, faces bool
	}{
		"both on":     {nil, true, true},
		"search only": {[]worldSetting{searchOnly}, true, false},
		"faces only":  {[]worldSetting{facesOnly}, false, true},
		"both off":    {[]worldSetting{bothOff}, false, false},
	} {
		w := newRecognitionWorld(t, expected.settings...)
		got := w.apiObject(http.MethodGet, "/api/v1/status", nil)["recognition"]
		offers, _ := got.(map[string]any)
		if len(offers) != 2 || offers["search"] != expected.search || offers["faces"] != expected.faces {
			t.Errorf("%s: recognition = %v, want search %v and faces %v", name, got, expected.search, expected.faces)
		}
	}

	stored := newRecognitionWorld(t, bothOff)
	stored.backUp("one")
	stored.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	offers := stored.apiObject(http.MethodGet, "/api/v1/status", nil)["recognition"].(map[string]any)
	if offers["faces"] != true {
		t.Error("faces off with people stored does not offer them")
	}
}

func TestTheSearchAnswerFieldByField(t *testing.T) {
	w := searchableWorld(t)

	first := w.apiObject(http.MethodGet, "/api/v1/photos/search?find=dog&kind=all&limit=2", nil)

	wantFields(t, "the answer", first, "items", "total", "has_more", "next_offset", "indexed", "library")
	if got := mediaKeys(t, first); !slices.Equal(got, []string{"dog", "beachdog"}) {
		t.Errorf("the first page holds %v, want the two closest, best first", got)
	}
	if first["total"] != 3.0 || first["has_more"] != true || first["next_offset"] != 2.0 ||
		first["indexed"] != 3.0 || first["library"] != 4.0 {
		t.Errorf("the counts are %v", first)
	}
	second := w.apiObject(http.MethodGet, "/api/v1/photos/search?find=dog&limit=2&offset=2", nil)
	if got := mediaKeys(t, second); !slices.Equal(got, []string{"cat"}) || second["has_more"] != false ||
		second["next_offset"] != 3.0 {
		t.Errorf("the second page is %v %v", got, second)
	}
	past := w.apiObject(http.MethodGet, "/api/v1/photos/search?find=dog&offset=50", nil)
	if got := mediaKeys(t, past); len(got) != 0 || past["has_more"] != false {
		t.Errorf("past the end is %v", past)
	}

	listed := w.apiObject(http.MethodGet, "/api/v1/photos?limit=4", nil)["items"].([]any)
	found := first["items"].([]any)[0].(map[string]any)
	sameAsListed := listed[2].(map[string]any)
	if !maps.Equal(found, sameAsListed) {
		t.Errorf("a found item %v is not shaped as a listed one %v", found, sameAsListed)
	}
}

func TestSearchRefusals(t *testing.T) {
	w := searchableWorld(t)
	wantAPIError(t, w, http.MethodGet, "/api/v1/photos/search", nil, http.StatusBadRequest)
	wantAPIError(t, w, http.MethodGet, "/api/v1/photos/search?find=+++", nil, http.StatusBadRequest)

	off := newRecognitionWorld(t, facesOnly)
	wantAPIError(t, off, http.MethodGet, "/api/v1/photos/search?find=dog", nil, http.StatusConflict)

	w.search.breakDown()
	wantAPIError(t, w, http.MethodGet, "/api/v1/photos/search?find=beach", nil, http.StatusServiceUnavailable)
	if body := w.api(http.MethodGet, "/api/v1/photos/search?find=beach", nil).Body.String(); strings.Contains(body, "http") ||
		strings.Contains(body, "beach") {
		t.Errorf("the refusal gives away an address or the phrase: %s", body)
	}
}

func TestListingPhotosNarrowsToAPersonAndIsOtherwiseAsItWas(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "three", "one")

	all := w.apiObject(http.MethodGet, "/api/v1/photos", nil)
	wantFields(t, "the listing", all, "items", "total", "has_more", "next_offset")
	if got := mediaKeys(t, all); !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Errorf("everything is %v", got)
	}

	hers := w.apiObject(http.MethodGet, "/api/v1/photos?person="+number(ada), nil)
	if got := mediaKeys(t, hers); !slices.Equal(got, []string{"one", "three"}) || hers["total"] != 2.0 {
		t.Errorf("Ada's photos are %v of %v", got, hers["total"])
	}
}

func TestThePeopleAnswerFieldByField(t *testing.T) {
	w, ada, other := twoAlike(t, "Ada", "")
	hidden := w.personIn("Hidden", map[int]int8{nobodyLook: 127}, "one")
	shut := true
	if err := w.server.store.ChangePerson(hidden, store.PersonChange{Hidden: &shut}); err != nil {
		t.Fatal(err)
	}

	answer := w.apiObject(http.MethodGet, "/api/v1/people", nil)

	wantFields(t, "the answer", answer, "people", "suggestions", "scanned", "library")
	people := answer["people"].([]any)
	if len(people) != 2 {
		t.Fatalf("%d people without hidden=1, want the two visible: %v", len(people), people)
	}
	first := people[0].(map[string]any)
	wantFields(t, "a person", first, "id", "name", "photos", "hidden", "cover_url")
	if first["id"] != float64(ada) || first["name"] != "Ada" || first["photos"] != 1.0 || first["hidden"] != false {
		t.Errorf("the named one is %v", first)
	}
	if cover, _ := first["cover_url"].(string); !strings.HasPrefix(cover, "/people/"+number(ada)+"/cover?v=") {
		t.Errorf("cover_url = %q", cover)
	}
	suggestions := answer["suggestions"].([]any)
	if len(suggestions) != 1 {
		t.Fatalf("suggestions = %v, want one", suggestions)
	}
	pair := suggestions[0].(map[string]any)
	wantFields(t, "a suggestion", pair, "a", "b")
	wantFields(t, "a suggested person", pair["a"].(map[string]any), "id", "name", "photos", "hidden", "cover_url")
	ids := []float64{pair["a"].(map[string]any)["id"].(float64), pair["b"].(map[string]any)["id"].(float64)}
	slices.Sort(ids)
	if !slices.Equal(ids, []float64{float64(ada), float64(other)}) {
		t.Errorf("the suggestion is of %v", ids)
	}
	if answer["scanned"] != 3.0 || answer["library"] != 3.0 {
		t.Errorf("scanned %v of %v, want 3 of 3", answer["scanned"], answer["library"])
	}

	everybody := w.apiObject(http.MethodGet, "/api/v1/people?hidden=1", nil)["people"].([]any)
	flags := map[float64]any{}
	for _, person := range everybody {
		flags[person.(map[string]any)["id"].(float64)] = person.(map[string]any)["hidden"]
	}
	want := map[float64]any{float64(ada): false, float64(other): false, float64(hidden): true}
	if !maps.Equal(flags, want) {
		t.Errorf("hidden=1 answers %v, want everybody with their flag %v", flags, want)
	}
}

func TestNobodyIsAnEmptyListAndNeverNull(t *testing.T) {
	w := newRecognitionWorld(t)

	body := w.api(http.MethodGet, "/api/v1/people", nil).Body.String()

	wantAll(t, body, `"people":[]`, `"suggestions":[]`)
	w.backUp("one")
	wantAll(t, w.api(http.MethodGet, "/api/v1/photos/search?find=dog", nil).Body.String(), `"items":[]`)
}

func TestChangingPeopleThroughTheAPI(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three", "four")
	ada := w.personIn("", map[int]int8{adasLook: 127}, "one", "two")
	bea := w.personIn("Bea", map[int]int8{beasLook: 127}, "three")
	cid := w.personIn("", map[int]int8{nobodyLook: 127}, "four")
	person := func(id int64) string { return "/api/v1/people/" + number(id) }

	patched := w.apiObject(http.MethodPatch, person(ada), map[string]any{"name": " Ada "})
	wantFields(t, "the patched person", patched, "id", "name", "photos", "hidden", "cover_url")
	if patched["name"] != "Ada" || patched["hidden"] != false {
		t.Errorf("renaming answered %v", patched)
	}
	hidden := w.apiObject(http.MethodPatch, person(ada), map[string]any{"hidden": true})
	if hidden["hidden"] != true || hidden["name"] != "Ada" {
		t.Errorf("hiding answered %v, and must leave the name", hidden)
	}

	kept := w.api(http.MethodPost, "/api/v1/people/keep-apart", map[string]any{"a": ada, "b": bea})
	if kept.Code != http.StatusNoContent || kept.Body.Len() != 0 {
		t.Errorf("keep-apart returned %d %q, want 204", kept.Code, kept.Body.String())
	}
	if apart, err := w.server.store.KeptApart(); err != nil || len(apart) != 1 {
		t.Errorf("kept apart: %v %v", apart, err)
	}

	merged := w.apiObject(http.MethodPost, person(cid)+"/merge", map[string]any{"other": ada})
	wantFields(t, "the merged person", merged, "id", "name", "photos", "hidden", "cover_url")
	if merged["id"] != float64(cid) || merged["photos"] != 3.0 || merged["name"] != "Ada" {
		t.Errorf("merging answered %v, want the one in the address with the other's photos and name", merged)
	}

	removed := w.api(http.MethodPost, person(cid)+"/remove-photos", map[string]any{"media_keys": []string{"one"}})
	if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
		t.Errorf("remove-photos returned %d %q, want 204", removed.Code, removed.Body.String())
	}
	if now, err := w.server.store.Person(cid); err != nil || now.Photos != 2 {
		t.Errorf("after removing one: %+v %v", now, err)
	}
}

func TestPeopleRefusals(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	mine := "/api/v1/people/" + number(ada)

	for _, unknown := range []struct {
		method, path string
		payload      any
	}{
		{http.MethodPatch, "/api/v1/people/999", map[string]any{"name": "X"}},
		{http.MethodPatch, "/api/v1/people/0", map[string]any{"name": "X"}},
		{http.MethodPatch, "/api/v1/people/abc", map[string]any{"name": "X"}},
		{http.MethodPost, "/api/v1/people/999/merge", map[string]any{"other": ada}},
		{http.MethodPost, mine + "/merge", map[string]any{"other": 999}},
		{http.MethodPost, mine + "/merge", map[string]any{}},
		{http.MethodPost, "/api/v1/people/keep-apart", map[string]any{"a": ada, "b": 999}},
		{http.MethodPost, "/api/v1/people/999/remove-photos", map[string]any{"media_keys": []string{"one"}}},
	} {
		wantAPIError(t, w, unknown.method, unknown.path, unknown.payload, http.StatusNotFound)
	}

	wantAPIError(t, w, http.MethodPatch, mine, map[string]any{"name": strings.Repeat("é", 101)}, http.StatusBadRequest)
	wantAPIError(t, w, http.MethodPost, mine+"/merge", map[string]any{"other": ada}, http.StatusBadRequest)
	wantAPIError(t, w, http.MethodPost, "/api/v1/people/keep-apart", map[string]any{"a": ada, "b": ada}, http.StatusBadRequest)
	wantAPIError(t, w, http.MethodPost, mine+"/remove-photos", map[string]any{"media_keys": []string{}}, http.StatusBadRequest)
	wantAPIError(t, w, http.MethodPost, mine+"/remove-photos",
		map[string]any{"media_keys": make([]string, maxKeysPerRequest+1)}, http.StatusRequestEntityTooLarge)

	for _, path := range []string{mine, mine + "/merge", "/api/v1/people/keep-apart", mine + "/remove-photos"} {
		method := http.MethodPost
		if path == mine {
			method = http.MethodPatch
		}
		wantAPIError(t, w, method, path, "not an object", http.StatusBadRequest)
		wantAPIError(t, w, method, path, map[string]any{"name": strings.Repeat("a", 2<<20)}, http.StatusBadRequest)
	}

	for _, path := range []string{"/api/v1/people", "/api/v1/photos/search?find=dog"} {
		if code := apiRequest(w.handler, http.MethodGet, path, "", nil, "").Code; code != http.StatusUnauthorized {
			t.Errorf("GET %s without a token returned %d, want 401", path, code)
		}
	}
}
