package web

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/recognition"
	"gpb/internal/store"
)

// The identities the service records what it has seen under, and the widths of its vectors. A
// change to either makes the seeded library look unseen, and these tests say so loudly.
const (
	searchIdentityInTests = "embeddinggemma-2 512px 70"
	describerInTests      = "mistral-5-nano in English"
	faceModelInTests      = "buffalo_l"
	searchVectorWidth     = 768
	faceVectorWidth       = 512
)

const (
	testSearchKey      = "sk-test-0123456789-never-to-be-shown"
	testDescriptionKey = "sk-describe-9876543210-never-to-be-shown"
)

var newestInTheWorld = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// recognitionWorld is a signed-in server with search and faces on, a stand-in for the search
// service, and a library seeded as the sweep would have left it. Seed before the first request:
// the service reads what is stored once.
type recognitionWorld struct {
	t       *testing.T
	server  *Server
	handler http.Handler
	cookie  *http.Cookie
	search  *standInSearch
	added   int
}

type worldSetting func(*config.Config)

func searchOnly(cfg *config.Config) { cfg.Faces.URL = "" }
func facesOnly(cfg *config.Config)  { cfg.Search.URL, cfg.Search.APIKey = "", "" }
func bothOff(cfg *config.Config)    { searchOnly(cfg); facesOnly(cfg) }

// describing gives descriptions an address nothing is ever sent to, since no test runs the writer,
// and no hours, so that what the pages say does not depend on when the tests are run.
func describing(cfg *config.Config) {
	cfg.Descriptions.URL, cfg.Descriptions.APIKey = "http://127.0.0.1:1", testDescriptionKey
	cfg.Descriptions.From, cfg.Descriptions.Until = "", ""
}

func newRecognitionWorld(t *testing.T, settings ...worldSetting) *recognitionWorld {
	t.Helper()
	server, _ := testServer(t)
	search := newStandInSearch(t)

	server.cfg.Search = config.Search{URL: search.URL, Model: "embeddinggemma-2", APIKey: testSearchKey}
	// Nothing is ever asked of the face service here: only the sweep does, and no test runs it
	// unless it gives an address of its own.
	server.cfg.Faces = config.Faces{URL: "http://127.0.0.1:1", Model: faceModelInTests}
	for _, change := range settings {
		change(&server.cfg)
	}
	if err := server.cfg.Save(); err != nil {
		t.Fatalf("saving the config: %v", err)
	}
	server.recognition = recognition.New(recognition.Options{
		Search: server.cfg.Search, Faces: server.cfg.Faces, Store: server.store,
	})
	server.describer = recognition.NewDescriber(recognition.DescriberOptions{
		Descriptions: server.cfg.Descriptions, Store: server.store,
	})

	world := &recognitionWorld{t: t, server: server, handler: server.Handler(), search: search}
	world.cookie = login(t, world.handler)
	return world
}

// backUp adds a photo that is on disk, each an hour older than the one before it.
func (w *recognitionWorld) backUp(keys ...string) {
	w.t.Helper()
	for _, key := range keys {
		w.backUpItem(store.MediaItem{MediaKey: key, Filename: key + ".jpg"})
	}
}

func (w *recognitionWorld) backUpVideo(key string) {
	w.t.Helper()
	w.backUpItem(store.MediaItem{MediaKey: key, Filename: key + ".mp4", IsVideo: true})
}

func (w *recognitionWorld) backUpItem(item store.MediaItem) {
	w.t.Helper()
	w.added++
	item.CapturedAt = newestInTheWorld.Add(-time.Duration(w.added) * time.Hour)
	item.SHA256 = "sha-" + item.MediaKey
	item.SizeBytes = 1
	item.LocalPath = filepath.Join(w.server.cfg.PoolDir(), item.Filename)
	if err := os.MkdirAll(w.server.cfg.PoolDir(), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(item.LocalPath, drawnPicture(w.t, w.added), 0o600); err != nil {
		w.t.Fatal(err)
	}
	if err := w.server.store.UpsertItem(item, newestInTheWorld); err != nil {
		w.t.Fatal(err)
	}
	if err := w.server.store.MarkDownloaded(item, newestInTheWorld); err != nil {
		w.t.Fatal(err)
	}
}

// drawnPicture is obviously nobody: two flat colours.
func drawnPicture(t *testing.T, shade int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(picture, picture.Bounds(), image.NewUniform(color.RGBA{R: uint8(40 * shade), G: 90, B: 160, A: 255}),
		image.Point{}, draw.Src)
	draw.Draw(picture, image.Rect(20, 20, 44, 44), image.NewUniform(color.RGBA{R: 240, G: 220, B: 90, A: 255}),
		image.Point{}, draw.Src)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// axes is a stored vector with its weight on the axes given.
func axes(width int, weights map[int]int8) []byte {
	stored := make([]byte, width)
	for axis, weight := range weights {
		stored[axis] = byte(weight)
	}
	return stored
}

// seen records what search saw in a picture: how much of each of the things a phrase can ask for.
func (w *recognitionWorld) seen(key string, weights map[int]int8) {
	w.t.Helper()
	scan := store.PictureScan{MediaKey: key, Readable: true, Vector: axes(searchVectorWidth, weights)}
	if _, err := w.server.store.SaveSearchScans(searchIdentityInTests, []store.PictureScan{scan}, newestInTheWorld); err != nil {
		w.t.Fatal(err)
	}
}

// personIn makes one person with a face in each of the items. Two people whose looks are close
// are suggested as one.
func (w *recognitionWorld) personIn(name string, look map[int]int8, keys ...string) int64 {
	w.t.Helper()
	var person int64
	err := w.server.store.EditFaces(func(edit *store.FaceEdit) error {
		var err error
		if person, err = edit.NewPerson(); err != nil {
			return err
		}
		for _, key := range keys {
			face := store.Face{MediaKey: key, Person: person, Score: 0.9,
				Box:    store.Box{X0: 0.25, Y0: 0.25, X1: 0.75, Y1: 0.75},
				Vector: axes(faceVectorWidth, look)}
			if _, err := edit.AddFace(face); err != nil {
				return err
			}
			if err := edit.RecordScan(key, faceModelInTests, true, newestInTheWorld); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		w.t.Fatal(err)
	}
	if name != "" {
		if err := w.server.store.ChangePerson(person, store.PersonChange{Name: &name}); err != nil {
			w.t.Fatal(err)
		}
	}
	return person
}

func (w *recognitionWorld) get(path string) *httptest.ResponseRecorder {
	return get(w.handler, path, w.cookie)
}

// page is a page that has to come up.
func (w *recognitionWorld) page(path string) string {
	w.t.Helper()
	recorder := w.get(path)
	if recorder.Code != http.StatusOK {
		w.t.Fatalf("GET %s returned %d, want 200: %s", path, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func (w *recognitionWorld) api(method, path string, payload any) *httptest.ResponseRecorder {
	return apiJSON(w.handler, method, path, w.cookie.Value, payload)
}

// apiObject is an answer that has to be a 200, field by field.
func (w *recognitionWorld) apiObject(method, path string, payload any) map[string]any {
	w.t.Helper()
	recorder := w.api(method, path, payload)
	if recorder.Code != http.StatusOK {
		w.t.Fatalf("%s %s returned %d, want 200: %s", method, path, recorder.Code, recorder.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		w.t.Fatalf("%s %s did not answer with JSON: %v", method, path, err)
	}
	return answer
}

// described records what the writer of descriptions brought back for a picture.
func (w *recognitionWorld) described(key, text string) {
	w.t.Helper()
	w.recordDescription(store.PictureDescription{MediaKey: key, Text: text, MadeBy: describerInTests})
}

func (w *recognitionWorld) failedToDescribe(key string) {
	w.t.Helper()
	w.recordDescription(store.PictureDescription{MediaKey: key, MadeBy: describerInTests, Failed: true})
}

func (w *recognitionWorld) recordDescription(description store.PictureDescription) {
	w.t.Helper()
	description.DescribedAt = newestInTheWorld
	if written, err := w.server.store.SaveDescription(description); err != nil || !written {
		w.t.Fatalf("recording a description of %s: written %v, %v", description.MediaKey, written, err)
	}
}

// keysInOrder are the grid's cells as the page lays them out.
func keysInOrder(body string) []string {
	var keys []string
	for rest := body; ; {
		_, after, found := strings.Cut(rest, `data-key="`)
		if !found {
			return keys
		}
		key, after, _ := strings.Cut(after, `"`)
		keys, rest = append(keys, key), after
	}
}

func (w *recognitionWorld) waitFor(condition func(recognition.Status) bool) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	service := w.server.recognition.(*recognition.Service)
	go func() {
		defer close(stopped)
		service.Run(ctx)
	}()
	w.t.Cleanup(func() {
		cancel()
		<-stopped
	})
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		status, err := service.Status()
		if err != nil {
			w.t.Fatal(err)
		}
		if condition(status) {
			return
		}
	}
	w.t.Fatal("the service never got to the state the test is about")
}

// standInSearch answers the embeddings endpoint for phrases: "dog" is the first thing, "beach" the
// second, anything else a third.
type standInSearch struct {
	*httptest.Server

	mu      sync.Mutex
	phrases []string
	broken  bool
}

const (
	dogAxis = 1 + iota
	beachAxis
	otherAxis
)

func newStandInSearch(t *testing.T) *standInSearch {
	t.Helper()
	s := &standInSearch{}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *standInSearch) breakDown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken = true
}

func (s *standInSearch) serve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Input []any `json:"input"`
	}
	s.mu.Lock()
	broken := s.broken
	s.mu.Unlock()
	if broken || r.URL.Path != "/v1/embeddings" || json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "no", http.StatusBadGateway)
		return
	}
	var data []map[string]any
	for i, input := range body.Input {
		phrase, _ := input.(string)
		s.mu.Lock()
		s.phrases = append(s.phrases, phrase)
		s.mu.Unlock()
		axis := otherAxis
		switch {
		case strings.HasSuffix(phrase, "dog"):
			axis = dogAxis
		case strings.HasSuffix(phrase, "beach"):
			axis = beachAxis
		}
		vector := make([]float64, searchVectorWidth)
		vector[axis] = 1
		data = append(data, map[string]any{"index": i, "embedding": vector})
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data})
}
