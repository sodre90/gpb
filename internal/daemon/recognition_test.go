package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/store"
)

// lookingDaemon is a whole daemon, not started, whose search service is one that likes everything.
func lookingDaemon(t *testing.T, settings ...func(*config.Config)) *Daemon {
	t.Helper()
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Input []any }
		json.NewDecoder(r.Body).Decode(&request)
		var data []map[string]any
		for i := range request.Input {
			vector := make([]float64, 768)
			vector[0] = 1
			data = append(data, map[string]any{"index": i, "embedding": vector})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(search.Close)

	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Search.URL = search.URL
	for _, set := range settings {
		set(&cfg)
	}
	daemon, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.store.Close() })
	return daemon
}

func backUp(t *testing.T, d *Daemon, key string) {
	t.Helper()
	path := filepath.Join(d.cfg.DataDir(), key+".jpg")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := jpeg.Encode(file, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	item := store.MediaItem{MediaKey: key, Filename: key + ".jpg", CapturedAt: time.Now(), LocalPath: path, SizeBytes: 1}
	if err := d.store.UpsertItem(item, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := d.store.MarkDownloaded(item, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, happened func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !happened() {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func indexed(t *testing.T, d *Daemon) int {
	t.Helper()
	found, err := d.recognition.Search(context.Background(), "anything", store.Where{})
	if err != nil {
		t.Fatal(err)
	}
	return found.Indexed
}

func TestAnItemTheStoreRemovesLeavesTheSearchAtOnce(t *testing.T) {
	daemon := lookingDaemon(t)
	backUp(t, daemon, "a")
	stop := daemon.startSweep(context.Background())
	defer stop()
	eventually(t, "the sweep to look at it", func() bool { return indexed(t, daemon) == 1 })

	if err := daemon.store.Forget("a"); err != nil {
		t.Fatal(err)
	}

	if left := indexed(t, daemon); left != 0 {
		t.Errorf("%d pictures still in the index", left)
	}
}

func TestARunThatFinishesWakesTheSweep(t *testing.T) {
	daemon := lookingDaemon(t)
	backUp(t, daemon, "a")
	stop := daemon.startSweep(context.Background())
	defer stop()
	eventually(t, "the first round", func() bool { return indexed(t, daemon) == 1 })
	// The next round is a quarter of an hour off, so only being woken can find this one soon.
	time.Sleep(100 * time.Millisecond)
	backUp(t, daemon, "b")

	if _, err := daemon.runner.claim("sync"); err != nil {
		t.Fatal(err)
	}
	daemon.runner.release()

	eventually(t, "what the run brought", func() bool { return indexed(t, daemon) == 2 })
}

func TestTheRunIsOverWhenItsEndIsTold(t *testing.T) {
	runner := NewRunner(config.Defaults(), nil, nil)
	var seen []string
	runner.finished = func() { seen = append(seen, runner.Activity()) }

	runner.claim("sync")
	runner.release()

	if len(seen) != 1 || seen[0] != "" {
		t.Errorf("told with %q still running", seen)
	}
}

// vectorsIn is -1 while there is no database there. Opening one that is missing would make it.
func vectorsIn(t *testing.T, path string) int {
	t.Helper()
	return rowsIn(t, path, "picture_vectors")
}

func rowsIn(t *testing.T, path, table string) int {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		return -1
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
		return -1
	}
	return count
}

func TestWhatIsErasedLeavesTheDatabaseCopySoonAfter(t *testing.T) {
	daemon := lookingDaemon(t)
	daemon.eraseSettles = 20 * time.Millisecond
	copyPath := filepath.Join(daemon.cfg.DataDir(), databaseCopyFileName)
	backUp(t, daemon, "a")
	backUp(t, daemon, "b")
	stop := daemon.startSweep(context.Background())
	eventually(t, "the sweep to look at them", func() bool { return indexed(t, daemon) == 2 })
	stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		daemon.copyDatabaseOnSchedule(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	eventually(t, "the first copy", func() bool { return vectorsIn(t, copyPath) == 2 })

	if err := daemon.store.Forget("a"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a copy without the forgotten item", func() bool { return vectorsIn(t, copyPath) == 1 })

	before, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.recognition.DeleteFaces(true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a copy after deleting face data", func() bool {
		after, err := os.Stat(copyPath)
		owed, owedErr := daemon.store.FreshCopyOwed()
		return err == nil && owedErr == nil && !owed && !os.SameFile(before, after)
	})
}

// describingDaemon is one that also has descriptions written, at any time of day, by a chat server
// that tells no model states.
func describingDaemon(t *testing.T) *Daemon {
	t.Helper()
	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			http.NotFound(w, r)
			return
		}
		io.ReadAll(r.Body)
		io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"A grey square."}}]}`)
	}))
	t.Cleanup(chat.Close)
	return lookingDaemon(t, func(cfg *config.Config) {
		cfg.Descriptions.URL = chat.URL
		cfg.Descriptions.From, cfg.Descriptions.Until = "", ""
	})
}

func hasDescription(t *testing.T, d *Daemon, key string) bool {
	t.Helper()
	_, found, err := d.store.Description(key)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestARunThatFinishesWakesTheWriterOfDescriptions(t *testing.T) {
	daemon := describingDaemon(t)
	backUp(t, daemon, "a")
	stop := daemon.startSweep(context.Background())
	defer stop()
	eventually(t, "the first description", func() bool { return hasDescription(t, daemon, "a") })
	// The next look is a quarter of an hour off, so only being woken can find this one soon.
	time.Sleep(100 * time.Millisecond)
	backUp(t, daemon, "b")

	if _, err := daemon.runner.claim("sync"); err != nil {
		t.Fatal(err)
	}
	daemon.runner.release()

	eventually(t, "a description of what the run brought", func() bool { return hasDescription(t, daemon, "b") })
}

func TestAnErasedDescriptionLeavesTheDatabaseCopySoonAfter(t *testing.T) {
	daemon := describingDaemon(t)
	daemon.eraseSettles = 20 * time.Millisecond
	copyPath := filepath.Join(daemon.cfg.DataDir(), databaseCopyFileName)
	described := func() int { return rowsIn(t, copyPath, "picture_descriptions") }
	backUp(t, daemon, "a")
	backUp(t, daemon, "b")
	stop := daemon.startSweep(context.Background())
	eventually(t, "both descriptions", func() bool {
		return hasDescription(t, daemon, "a") && hasDescription(t, daemon, "b")
	})
	stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		daemon.copyDatabaseOnSchedule(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	eventually(t, "the first copy", func() bool { return described() == 2 })

	if err := daemon.store.Forget("a"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a copy without the forgotten item's description", func() bool { return described() == 1 })

	if err := daemon.describer.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a copy with no description", func() bool { return described() == 0 })
}

func TestManyErasuresInARowAreWaitedOut(t *testing.T) {
	daemon := &Daemon{erased: make(chan struct{}, 1), eraseSettles: 100 * time.Millisecond}
	var last atomic.Pointer[time.Time]
	go func() {
		for range 10 {
			time.Sleep(20 * time.Millisecond)
			now := time.Now()
			last.Store(&now)
			daemon.copyDatabaseSoon()
		}
	}()

	if !daemon.waitForErasingToSettle(context.Background()) {
		t.Fatal("gave up")
	}
	if at := last.Load(); at == nil || time.Since(*at) < 100*time.Millisecond {
		t.Errorf("went ahead while they were still coming, the last at %v", at)
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if daemon.waitForErasingToSettle(stopped) {
		t.Error("went ahead although stopping")
	}
}

// The pages are handed a writer that is switched off when they are handed none, so the wiring shows
// only in what they answer.
func TestThePagesAreHandedTheWriterOfDescriptions(t *testing.T) {
	const password = "hunter2hunter2"
	hash, err := config.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	daemon := lookingDaemon(t, func(cfg *config.Config) {
		cfg.Descriptions.URL = "http://127.0.0.1:1"
		cfg.Web.PasswordHash = hash
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	})
	backUp(t, daemon, "a")
	pages := daemon.web.Handler()
	asked := func(request *http.Request) map[string]any {
		t.Helper()
		recorder := httptest.NewRecorder()
		pages.ServeHTTP(recorder, request)
		var answer map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s answered %d: %v", request.URL.Path, recorder.Code, err)
		}
		return answer
	}

	signIn := httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"password":"`+password+`"}`))
	signIn.Header.Set("Content-Type", "application/json")
	token, _ := asked(signIn)["token"].(string)
	info := httptest.NewRequest(http.MethodGet, "/api/v1/photos/a/info", nil)
	info.Header.Set("Authorization", "Bearer "+token)

	if state := asked(info)["description_state"]; state != "waiting" {
		t.Errorf("description_state = %v, want waiting", state)
	}
}
