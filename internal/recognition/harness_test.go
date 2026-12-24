package recognition

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/store"
)

var newestCapture = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// library is a real store and a pool of files. Every picture in it is one flat colour, its shade,
// which is how the fake services tell them apart.
type library struct {
	t     *testing.T
	dir   string
	path  string
	store *store.Store
	added int
}

func newLibrary(t *testing.T) *library {
	t.Helper()
	dir := t.TempDir()
	l := &library{t: t, dir: dir, path: filepath.Join(dir, "gpb.db")}
	l.open()
	t.Cleanup(func() { l.store.Close() })
	return l
}

func (l *library) open() {
	l.t.Helper()
	opened, err := store.Open(l.path)
	if err != nil {
		l.t.Fatal(err)
	}
	l.store = opened
}

func (l *library) restart() {
	l.t.Helper()
	if err := l.store.Close(); err != nil {
		l.t.Fatal(err)
	}
	l.open()
}

type item struct {
	store.MediaItem
	contents []byte
}

type itemOption func(*item)

func copyOf(sha string) itemOption { return func(i *item) { i.SHA256 = sha } }

func video(i *item) { i.IsVideo = true }

// onlyAtGoogle is a file nothing here can decode, the way a HEIC is.
func onlyAtGoogle(i *item) {
	i.contents = []byte("\x00\x00\x00\x18ftypheic")
	i.ThumbnailURL = "https://lh3.googleusercontent.com/pw/nothing"
}

// add backs up one more picture, older than all those before it, so the sweep meets them in the
// order they were added.
func (l *library) add(key string, shade int, options ...itemOption) {
	l.t.Helper()
	l.added++
	added := &item{
		MediaItem: store.MediaItem{MediaKey: key, Filename: key + ".jpg",
			CapturedAt: newestCapture.Add(-time.Duration(l.added) * time.Hour),
			SHA256:     "sha-" + key, LocalPath: filepath.Join(l.dir, key+".jpg"), SizeBytes: 1},
		contents: flatJPEG(l.t, shade, 64, 48),
	}
	for _, option := range options {
		option(added)
	}
	if err := os.WriteFile(added.LocalPath, added.contents, 0o600); err != nil {
		l.t.Fatal(err)
	}
	if err := l.store.UpsertItem(added.MediaItem, newestCapture); err != nil {
		l.t.Fatal(err)
	}
	if err := l.store.MarkDownloaded(added.MediaItem, newestCapture); err != nil {
		l.t.Fatal(err)
	}
}

func (l *library) forget(key string) {
	l.t.Helper()
	if err := l.store.Forget(key); err != nil {
		l.t.Error(err)
	}
}

// breakWrites has the database refuse something, through a connection of the test's own.
func (l *library) breakWrites(trigger string) {
	l.t.Helper()
	l.execute("CREATE TRIGGER broken " + trigger + " BEGIN SELECT RAISE(ABORT, 'broken on purpose'); END")
}

func (l *library) mendWrites() {
	l.t.Helper()
	l.execute("DROP TRIGGER broken")
}

func (l *library) execute(statement string) {
	l.t.Helper()
	db, err := sql.Open("sqlite", l.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		l.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statement); err != nil {
		l.t.Fatal(err)
	}
}

// countedRenditions is Google as far as these tests need it: one picture, however it is asked.
type countedRenditions struct {
	asked   atomic.Int32
	picture []byte
}

func (c *countedRenditions) Rendition(_ context.Context, _ string, _ int, w io.Writer) (int64, error) {
	c.asked.Add(1)
	written, err := w.Write(c.picture)
	return int64(written), err
}

const noSuchShade = -1

func shadeColour(shade int) color.RGBA {
	level := func(n int) uint8 { return uint8(20 + 50*(n%5)) }
	return color.RGBA{R: level(shade), G: level(shade / 5), B: level(shade / 25), A: 255}
}

// shadeOf reads a picture's shade back, and noSuchShade for one that is not flat, as the built-in
// test picture is not.
func shadeOf(picture image.Image) int {
	bounds := picture.Bounds()
	first, _, _, _ := picture.At(bounds.Min.X, bounds.Min.Y).RGBA()
	last, _, _, _ := picture.At(bounds.Max.X-1, bounds.Max.Y-1).RGBA()
	if math.Abs(float64(first>>8)-float64(last>>8)) > 40 {
		return noSuchShade
	}
	r, g, b, _ := picture.At(bounds.Dx()/2, bounds.Dy()/2).RGBA()
	level := func(v uint32) int { return int(math.Round((float64(v>>8) - 20) / 50)) }
	return level(r) + 5*level(g) + 25*level(b)
}

func flatJPEG(t *testing.T, shade, width, height int) []byte {
	t.Helper()
	flat := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(flat, flat.Bounds(), image.NewUniform(shadeColour(shade)), image.Point{}, draw.Src)
	var out strings.Builder
	if err := jpeg.Encode(&out, flat, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return []byte(out.String())
}

// along builds a vector from the weight it puts on each axis. With weights that add up to one, two
// of them are as similar as the sum of the square roots of the products over their shared axes.
func along(width int, weights map[int]float64) []float64 {
	vector := make([]float64, width)
	for axis, weight := range weights {
		vector[axis] = math.Sqrt(weight)
	}
	return vector
}

// lookOf is one sighting of somebody: sightings with the same who are 0.9 similar to each other,
// and those of different people not at all.
func lookOf(who, sighting int) []float64 {
	return along(faceWidth, map[int]float64{who: 0.9, 100 + sighting: 0.1})
}

func subject(axis int) []float64 { return along(searchWidth, map[int]float64{axis: 1}) }

// fakeSearch answers the embeddings endpoint. A picture's vector is chosen by its shade, and a
// phrase's by its words.
type fakeSearch struct {
	*httptest.Server
	t *testing.T

	mu       sync.Mutex
	requests [][]int
	phrases  []string
	bodies   []map[string]any
	keys     []string

	pictureVector func(shade int) []float64
	phraseVector  func(text string) []float64
	refuse        func(shades []int) int
	meet          func(shades []int)
}

func newFakeSearch(t *testing.T) *fakeSearch {
	f := &fakeSearch{t: t,
		pictureVector: func(shade int) []float64 { return subject(shade + 1) },
		phraseVector:  func(string) []float64 { return subject(1) },
		refuse:        func([]int) int { return 0 },
		meet:          func([]int) {},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSearch) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if r.URL.Path != "/v1/embeddings" || json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "unexpected", http.StatusTeapot)
		return
	}
	var shades []int
	var words []string
	for _, input := range body["input"].([]any) {
		if phrase, isPhrase := input.(string); isPhrase {
			words = append(words, phrase)
			continue
		}
		shades = append(shades, f.shadeIn(input))
	}

	f.mu.Lock()
	f.bodies = append(f.bodies, body)
	f.keys = append(f.keys, r.Header.Get("Authorization"))
	f.phrases = append(f.phrases, words...)
	if shades != nil {
		f.requests = append(f.requests, shades)
	}
	refuse, meet := f.refuse, f.meet
	f.mu.Unlock()

	meet(shades)
	if status := refuse(shades); status != 0 {
		http.Error(w, "no", status)
		return
	}
	// The entries go back last first: only their index says which is which.
	var data []map[string]any
	for i, word := range words {
		data = append(data, map[string]any{"index": i, "embedding": f.phraseVector(word)})
	}
	for i := len(shades) - 1; i >= 0; i-- {
		data = append(data, map[string]any{"index": i, "embedding": f.pictureVector(shades[i])})
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (f *fakeSearch) shadeIn(input any) int {
	part := input.([]any)[0].(map[string]any)
	address := part["image_url"].(map[string]any)["url"].(string)
	encoded, found := strings.CutPrefix(address, "data:image/jpeg;base64,")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if !found || err != nil || part["type"] != "image_url" {
		f.t.Errorf("a picture was not sent as a JPEG data address")
		return noSuchShade
	}
	picture, err := jpeg.Decode(strings.NewReader(string(raw)))
	if err != nil {
		f.t.Errorf("what was sent is not a JPEG: %v", err)
		return noSuchShade
	}
	return shadeOf(picture)
}

// askedAbout is the shades sent, the built-in test picture left out.
func (f *fakeSearch) askedAbout() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	shades := slices.DeleteFunc(slices.Concat(f.requests...), func(shade int) bool { return shade == noSuchShade })
	slices.Sort(shades)
	return shades
}

func (f *fakeSearch) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

type shownFace struct {
	box    store.Box
	score  float64
	vector []float64
}

func oneFace(vector []float64) []shownFace {
	return []shownFace{{box: store.Box{X0: 0.25, Y0: 0.25, X1: 0.75, Y1: 0.75}, score: 0.9, vector: vector}}
}

// fakeFaces answers Immich's predict endpoint with the faces given for each shade.
type fakeFaces struct {
	*httptest.Server
	t *testing.T

	mu      sync.Mutex
	asked   []int
	entries []string

	found   map[int][]shownFace
	refuse  func(shade int) int
	meet    func(shade int)
	asArray bool
}

func newFakeFaces(t *testing.T) *fakeFaces {
	f := &fakeFaces{t: t, found: map[int][]shownFace{},
		refuse: func(int) int { return 0 },
		meet:   func(int) {},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeFaces) serve(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("image")
	if r.URL.Path != "/predict" || err != nil {
		http.Error(w, "unexpected", http.StatusTeapot)
		return
	}
	picture, err := jpeg.Decode(file)
	if err != nil {
		http.Error(w, "not a picture", http.StatusBadRequest)
		return
	}
	shade := shadeOf(picture)

	f.mu.Lock()
	f.asked = append(f.asked, shade)
	f.entries = append(f.entries, r.FormValue("entries"))
	refuse, meet, found := f.refuse, f.meet, f.found[shade]
	f.mu.Unlock()

	meet(shade)
	if status := refuse(shade); status != 0 {
		http.Error(w, "no", status)
		return
	}
	bounds := picture.Bounds()
	width, height := float64(bounds.Dx()), float64(bounds.Dy())
	faces := []map[string]any{}
	for _, face := range found {
		var embedding any = face.vector
		if !f.asArray {
			encoded, _ := json.Marshal(face.vector)
			embedding = string(encoded)
		}
		faces = append(faces, map[string]any{"score": face.score, "embedding": embedding, "boundingBox": map[string]any{
			"x1": face.box.X0 * width, "y1": face.box.Y0 * height, "x2": face.box.X1 * width, "y2": face.box.Y1 * height}})
	}
	json.NewEncoder(w).Encode(map[string]any{"facial-recognition": faces, "imageWidth": bounds.Dx(), "imageHeight": bounds.Dy()})
}

func (f *fakeFaces) askedAbout() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	shades := slices.DeleteFunc(slices.Clone(f.asked), func(shade int) bool { return shade == noSuchShade })
	slices.Sort(shades)
	return shades
}

// service is one wired the way the daemon wires it, to whichever of the fakes are given.
func (l *library) service(search *fakeSearch, faces *fakeFaces, adjust ...func(*Options)) *Service {
	// The models are named even with a service off, as the config's defaults have them.
	options := Options{Store: l.store, Faces: config.Faces{Model: "buffalo_l"}}
	if search != nil {
		options.Search = config.Search{URL: search.URL, Model: "embeddinggemma-2"}
	}
	if faces != nil {
		options.Faces = config.Faces{URL: faces.URL, Model: "buffalo_l"}
	}
	for _, change := range adjust {
		change(&options)
	}
	s := New(options)
	l.store.OnForget(s.Forgotten)
	return s
}

func sweep(s *Service) {
	s.round(context.Background())
	s.retries.Wait()
}

// facesNow is every stored face, by the key of the item it is in.
func (l *library) facesNow() map[string][]store.Face {
	l.t.Helper()
	stored, err := l.store.StoredFaces(0, 100_000)
	if err != nil {
		l.t.Fatal(err)
	}
	byKey := map[string][]store.Face{}
	for _, face := range stored {
		byKey[face.MediaKey] = append(byKey[face.MediaKey], face)
	}
	return byKey
}

// personIn is who the one face of an item belongs to, and zero for nobody.
func (l *library) personIn(key string) int64 {
	l.t.Helper()
	faces := l.facesNow()[key]
	if len(faces) != 1 {
		l.t.Fatalf("%s holds %d faces, not one", key, len(faces))
	}
	return faces[0].Person
}

func (l *library) people() []Person {
	l.t.Helper()
	people, err := l.store.People(true)
	if err != nil {
		l.t.Fatal(err)
	}
	return people
}

func (l *library) progress(service store.ScanService, identity string) store.ScanProgress {
	l.t.Helper()
	progress, err := l.store.ScanProgress(service, identity)
	if err != nil {
		l.t.Fatal(err)
	}
	return progress
}

func (l *library) searchProgress() store.ScanProgress {
	return l.progress(store.ScanSearch, searchIdentity("embeddinggemma-2"))
}

func (l *library) faceProgress() store.ScanProgress {
	return l.progress(store.ScanFaces, "buffalo_l")
}

// inMemory describes what a service holds, so that it can be set beside what the database says.
func inMemory(faces *faceMemory, vectors *searchIndex) []string {
	var lines []string
	for _, record := range faces.records {
		lines = append(lines, strings.Join([]string{"face", number(record.id), record.key, record.picture,
			"person " + number(record.person), "not " + fmt.Sprint(slices.Sorted(maps.Keys(record.excluded)))}, " "))
	}
	for _, key := range vectors.keys {
		lines = append(lines, "vector "+key)
	}
	slices.Sort(lines)
	return lines
}

func number(n int64) string {
	encoded, _ := json.Marshal(n)
	return string(encoded)
}

func memoryMatchesTheDatabase(t *testing.T, s *Service) {
	t.Helper()
	faces, err := s.readFaces()
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := s.readVectors()
	if err != nil {
		t.Fatal(err)
	}
	held, stored := inMemory(s.people, s.vectors), inMemory(faces, vectors)
	if !slices.Equal(held, stored) {
		t.Errorf("memory and database disagree.\nmemory:   %q\ndatabase: %q", held, stored)
	}
}
