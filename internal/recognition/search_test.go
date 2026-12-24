package recognition

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gpb/internal/config"
	"gpb/internal/store"
)

// likeness is a picture that far from the subject every phrase of these tests is about.
func likeness(similarity float64, own int) []float64 {
	share := similarity * similarity
	return along(searchWidth, map[int]float64{1: share, 2 + own: 1 - share})
}

func searched(t *testing.T, s *Service, phrase string, where store.Where) []string {
	t.Helper()
	found, err := s.Search(context.Background(), phrase, where)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, item := range found.Items {
		keys = append(keys, item.MediaKey)
	}
	return keys
}

func indexedLibrary(t *testing.T) (*library, *Service, *fakeSearch, *fakeFaces) {
	l := newLibrary(t)
	search, faces := newFakeSearch(t), newFakeFaces(t)
	similarities := []float64{0.5, 0.9, 0.7, 0.8}
	search.pictureVector = func(shade int) []float64 {
		if shade == noSuchShade {
			return subject(0)
		}
		return likeness(similarities[shade], shade)
	}
	l.add("weak", 0)
	l.add("best", 1)
	l.add("third", 2, video)
	l.add("second", 3)
	for _, shade := range []int{1, 2, 3} {
		faces.found[shade] = oneFace(lookOf(1, shade))
	}
	s := l.service(search, faces)
	sweep(s)
	return l, s, search, faces
}

func TestSearchAnswersBestFirstWithinTheFilters(t *testing.T) {
	l, s, _, _ := indexedLibrary(t)
	err := l.store.MarkLocated([]store.Location{
		{MediaKey: "best", Latitude: 47.5, Longitude: 19.0, Known: true},
		{MediaKey: "weak", Latitude: 47.5, Longitude: 19.0, Known: true},
		{MediaKey: "second", Latitude: -33.9, Longitude: 151.2, Known: true},
	}, newestCapture)
	if err != nil {
		t.Fatal(err)
	}
	budapest := &store.Area{South: 47, North: 48, West: 18, East: 20}
	person := l.people()[0].ID

	for name, expected := range map[string]struct {
		where store.Where
		keys  []string
	}{
		"everything":           {store.Where{}, []string{"best", "second", "third", "weak"}},
		"photos":               {store.Where{Kind: store.KindPhoto}, []string{"best", "second", "weak"}},
		"videos":               {store.Where{Kind: store.KindVideo}, []string{"third"}},
		"a place":              {store.Where{Within: budapest}, []string{"best", "weak"}},
		"a person":             {store.Where{Person: person}, []string{"best", "second", "third"}},
		"a person's videos":    {store.Where{Person: person, Kind: store.KindVideo}, []string{"third"}},
		"a person in Budapest": {store.Where{Person: person, Within: budapest}, []string{"best"}},
	} {
		if got := searched(t, s, "a dog", expected.where); !slices.Equal(got, expected.keys) {
			t.Errorf("%s: %v, not %v", name, got, expected.keys)
		}
	}
}

func TestAPhraseIsSentOnceAndInTheModelsForm(t *testing.T) {
	_, s, search, _ := indexedLibrary(t)

	searched(t, s, "  kutya a hóban ", store.Where{})
	searched(t, s, "kutya a hóban", store.Where{Kind: store.KindVideo})

	want := []string{"task: search result | query: kutya a hóban"}
	if !slices.Equal(search.phrases, want) {
		t.Errorf("sent %q", search.phrases)
	}
	body := search.bodies[len(search.bodies)-1]
	if body["model"] != "embeddinggemma-2" || body["encoding_format"] != "float" || body["image_tokens"] != nil {
		t.Errorf("the phrase request: %v", body)
	}
	pictures := search.bodies[0]
	if pictures["image_tokens"] != float64(imageTokens) || pictures["encoding_format"] != "float" {
		t.Errorf("the picture request: model %v, tokens %v", pictures["model"], pictures["image_tokens"])
	}
}

func TestAnotherModelsPhraseIsSentBare(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	s := l.service(search, nil, func(o *Options) { o.Search.Model = "clip-vit" })

	searched(t, s, "a dog", store.Where{})

	if !slices.Equal(search.phrases, []string{"a dog"}) {
		t.Errorf("sent %q", search.phrases)
	}
}

func TestOnlyTheLastPhrasesAreRemembered(t *testing.T) {
	var memory phraseMemory
	for i := range rememberedPhrases {
		memory.remember(number(int64(i)), []int8{1})
	}
	memory.recall("0")
	memory.remember("one more", []int8{1})

	if _, held := memory.recall("0"); !held {
		t.Error("the one just used was dropped")
	}
	if _, held := memory.recall("1"); held {
		t.Error("the one unused longest was kept")
	}
	if len(memory.vectors) != rememberedPhrases {
		t.Errorf("%d remembered", len(memory.vectors))
	}
}

func TestSearchSaysWhatStandsInItsWay(t *testing.T) {
	l := newLibrary(t)
	ctx := context.Background()
	if _, err := l.service(nil, nil).Search(ctx, "a dog", store.Where{}); !errors.Is(err, ErrSearchOff) {
		t.Errorf("with no service: %v", err)
	}
	search := newFakeSearch(t)
	s := l.service(search, nil)
	if _, err := s.Search(ctx, "   ", store.Where{}); !errors.Is(err, ErrEmptyPhrase) {
		t.Errorf("with no phrase: %v", err)
	}
	search.refuse = func([]int) int { return http.StatusServiceUnavailable }
	if _, err := s.Search(ctx, "a dog", store.Where{}); !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("with the service failing: %v", err)
	}
	if status := searchStatus(t, s); status.Answering || !strings.HasPrefix(status.Problem, "The last search failed: ") {
		t.Errorf("after a search that failed the status is %+v", status)
	}
	search.refuse = func([]int) int { return 0 }
	if _, err := s.Search(ctx, "a dog", store.Where{}); err != nil {
		t.Errorf("a failed phrase was remembered: %v", err)
	}
	if status := searchStatus(t, s); !status.Answering || status.Problem != "" {
		t.Errorf("after a search that worked the status is %+v", status)
	}
}

func searchStatus(t *testing.T, s *Service) ServiceStatus {
	t.Helper()
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	return status.Search
}

func TestAFailedSearchDoesNotStopTheSweep(t *testing.T) {
	s := newLibrary(t).service(newFakeSearch(t), nil)

	s.searchHealth.phraseFailed(errBadAnswer)

	if s.searchHealth.isDown() {
		t.Error("one phrase that failed keeps the sweep from asking about pictures")
	}
}

func TestTheKeyIsSentAsABearerTokenAndOnlyWhenThereIsOne(t *testing.T) {
	l := newLibrary(t)
	search := newFakeSearch(t)
	searched(t, l.service(search, nil), "a dog", store.Where{})
	searched(t, l.service(search, nil, func(o *Options) { o.Search.APIKey = "k-1" }), "a dog", store.Where{})

	if !slices.Equal(search.keys, []string{"", "Bearer k-1"}) {
		t.Errorf("sent %q", search.keys)
	}
}

func TestAnAnswerGpbCannotUseIsRefused(t *testing.T) {
	wide := func(width int) []float64 { return along(width, map[int]float64{0: 1}) }
	entry := func(index int, vector []float64) map[string]any {
		return map[string]any{"index": index, "embedding": vector}
	}
	for name, data := range map[string][]map[string]any{
		"too few":        {entry(0, wide(searchWidth))},
		"the same twice": {entry(0, wide(searchWidth)), entry(0, wide(searchWidth))},
		"out of range":   {entry(0, wide(searchWidth)), entry(2, wide(searchWidth))},
		"another width":  {entry(0, wide(searchWidth)), entry(1, wide(512))},
		"no direction":   {entry(0, wide(searchWidth)), entry(1, make([]float64, searchWidth))},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"data": data})
		}))
		client := newSearchClient(config.Search{URL: server.URL, Model: "m"})
		if _, err := client.pictures(context.Background(), [][]byte{{1}, {2}}); !errors.Is(err, errBadAnswer) {
			t.Errorf("%s: %v", name, err)
		}
		server.Close()
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	reached := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer elsewhere.Close()
	server := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	defer server.Close()

	_, err := newFaceClient(config.Faces{URL: server.URL, Model: "m"}).detect(context.Background(), []byte{1})

	if err == nil || reached {
		t.Errorf("the photo followed the redirect: %v, %v", reached, err)
	}
}

func TestTheFaceRequestIsTheOneImmichExpects(t *testing.T) {
	faces := newFakeFaces(t)
	faces.found[0] = []shownFace{{box: store.Box{X0: 0.1, Y0: 0.2, X1: 0.5, Y1: 0.6}, score: 0.8, vector: lookOf(1, 0)}}
	client := newFaceClient(config.Faces{URL: faces.URL + "/", Model: "buffalo_l"})

	for _, asArray := range []bool{false, true} {
		faces.asArray = asArray
		found, err := client.detect(context.Background(), flatJPEG(t, 0, 100, 50))
		if err != nil || len(found) != 1 {
			t.Fatalf("as an array %v: %v", asArray, err)
		}
		box := found[0].box
		if math.Abs(box.X0-0.1) > 1e-9 || math.Abs(box.Y0-0.2) > 1e-9 || math.Abs(box.X1-0.5) > 1e-9 || math.Abs(box.Y1-0.6) > 1e-9 {
			t.Errorf("the box in fractions: %+v", box)
		}
		if found[0].score != 0.8 || len(found[0].vector) != faceWidth {
			t.Errorf("the face: %+v", found[0].score)
		}
	}

	var entries map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(faces.entries[0]), &entries); err != nil {
		t.Fatal(err)
	}
	task := entries["facial-recognition"]
	if task["detection"]["modelName"] != "buffalo_l" || task["recognition"]["modelName"] != "buffalo_l" ||
		task["detection"]["options"].(map[string]any)["minScore"] != 0.7 {
		t.Errorf("entries: %v", faces.entries[0])
	}
}

func TestStatusSaysHowFarEachHasGot(t *testing.T) {
	_, s, _, _ := indexedLibrary(t)

	status, err := s.Status()

	if err != nil {
		t.Fatal(err)
	}
	want := ServiceStatus{On: true, Answering: true, ScanProgress: store.ScanProgress{Library: 4, Scanned: 4}}
	if status.Search != want || status.Faces.ServiceStatus != want || !status.HasPeople ||
		status.Faces.Stopped || status.Faces.OtherModel {
		t.Errorf("status: %+v", status)
	}
}

func TestPeopleStayToBeSeenWithFacesOff(t *testing.T) {
	l, _, _, _ := indexedLibrary(t)

	off := l.service(nil, nil)

	if available, err := off.FacesAvailable(); err != nil || !available {
		t.Errorf("stored people are not offered: %v, %v", available, err)
	}
	status, err := off.Status()
	if err != nil || status.Faces.On || status.Search.On || !status.HasPeople ||
		status.Faces.ScanProgress != (store.ScanProgress{Library: 4, Scanned: 4}) {
		t.Errorf("status: %+v, %v", status, err)
	}
	if err := off.DeleteFaces(true); err != nil {
		t.Fatal(err)
	}
	if available, err := off.FacesAvailable(); err != nil || available {
		t.Errorf("with nothing left: %v, %v", available, err)
	}
}

func randomVectors(count, width int) [][]int8 {
	source := rand.New(rand.NewPCG(1, 2))
	vectors := make([][]int8, count)
	for i := range vectors {
		values := make([]float64, width)
		for j := range values {
			values[j] = source.NormFloat64()
		}
		vectors[i] = quantized(values)
	}
	return vectors
}

func TestTheIndexFindsTheSameNearestAsLookingAtEveryVector(t *testing.T) {
	const count, limit = 3*smallestShare + 17, 200
	vectors := randomVectors(count+1, searchWidth)
	query, vectors := vectors[count], vectors[:count]
	index := newSearchIndex()
	var all []match
	for i, vector := range vectors {
		key := number(int64(i))
		index.put(key, false, vector)
		all = append(all, match{key: key, score: float32(dot(query, vector)) / (length(query) * length(vector))})
	}
	// Moving the last one into a removed one's place must not change what is found.
	for i := range 100 {
		index.remove(number(int64(i * 7)))
	}
	all = slices.DeleteFunc(all, func(m match) bool { _, held := index.slots[m.key]; return !held })
	slices.SortFunc(all, bestFirst)
	var want []string
	for _, found := range all[:limit] {
		want = append(want, found.key)
	}

	got := index.nearest(query, limit, func(string, bool) bool { return true })

	if !slices.Equal(got, want) {
		t.Errorf("got %v and more, not %v", strings.Join(got[:5], " "), strings.Join(want[:5], " "))
	}
}

func BenchmarkNearest200Of100000(b *testing.B) {
	const count = 100_000
	vectors := randomVectors(count+1, searchWidth)
	index := newSearchIndex()
	for i, vector := range vectors[:count] {
		index.put(number(int64(i)), false, vector)
	}
	everything := func(string, bool) bool { return true }
	for b.Loop() {
		index.nearest(vectors[count], resultLimit, everything)
	}
}

func BenchmarkOneFaceAgainst180000(b *testing.B) {
	const count = 180_000
	vectors := randomVectors(count+1, faceWidth)
	memory := newFaceMemory()
	for i, vector := range vectors[:count] {
		memory.add(faceRecord{id: int64(i + 1), key: number(int64(i)), picture: number(int64(i)), person: int64(i%500 + 1)}, vector)
	}
	newFace := faceRecord{key: "new", picture: "new"}
	for b.Loop() {
		memory.choose(newFace, vectors[count])
	}
}

// A library of 100,000 photos holds some thousands of people, strangers in a crowd included.
func BenchmarkSuggestionsFor5000People(b *testing.B) {
	const count, people = 180_000, 5_000
	vectors := randomVectors(count, faceWidth)
	memory := newFaceMemory()
	for i, vector := range vectors {
		memory.add(faceRecord{id: int64(i + 1), key: number(int64(i)), picture: number(int64(i)), person: int64(i%people + 1)}, vector)
	}
	b.Run("averages", func(b *testing.B) {
		for b.Loop() {
			memory.averages()
		}
	})
	averages := memory.averages()
	b.Run("pairs", func(b *testing.B) {
		for b.Loop() {
			nearPairs(averages)
		}
	})
}
