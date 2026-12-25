package recognition

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/store"
)

const (
	residentHealth      = `{"status":"ok","models":{"seeing-model":"resident","other-model":"parked"}}`
	asleepHealth        = `{"status":"ok","models":{"other-model":"parked"},"parked":true}`
	otherResidentHealth = `{"status":"ok","models":{"seeing-model":"parked","other-model":"resident"}}`
	otherLoadingHealth  = `{"status":"ok","models":{"seeing-model":"resident","other-model":"loading"}}`
	unlistedHealth      = `{"status":"ok","models":{"other-model":"resident"}}`

	// hangsUp is a /health that closes the connection without an answer.
	hangsUp = -1
)

type chatReply struct {
	status  int
	content string
	finish  string
}

func says(content string) chatReply { return chatReply{content: content, finish: "stop"} }

func fails(status int) chatReply { return chatReply{status: status} }

// chatServer is a chat server whose /health the test sets, and which answers about a picture by
// its shade. The built-in test picture has no shade.
type chatServer struct {
	*httptest.Server
	t *testing.T

	mu           sync.Mutex
	healthStatus int
	healthBody   string
	looks        int
	lookKeys     []string
	asked        []int
	bodies       []map[string]any
	keys         []string
	underWay     int
	mostAtOnce   int
	forbidden    int
	takenBack    int

	reply func(shade int) chatReply
	meet  func(shade int, r *http.Request)
}

func newChatServer(t *testing.T) *chatServer {
	c := &chatServer{t: t, healthStatus: http.StatusOK, healthBody: residentHealth,
		reply: func(shade int) chatReply { return says(fmt.Sprintf("Picture %d.", shade)) },
		meet:  func(int, *http.Request) {},
	}
	c.Server = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	// A GET on a connection that is then closed would be sent a second time by the client.
	c.Config.SetKeepAlivesEnabled(false)
	c.Start()
	t.Cleanup(c.Close)
	return c
}

func (c *chatServer) health(status int, body string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.healthStatus, c.healthBody = status, body
}

func (c *chatServer) healthy(body string) { c.health(http.StatusOK, body) }

func (c *chatServer) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		c.serveHealth(w, r)
	case "/v1/chat/completions":
		c.serveChat(w, r)
	default:
		c.t.Errorf("asked for %s", r.URL.Path)
		http.Error(w, "unexpected", http.StatusTeapot)
	}
}

func (c *chatServer) serveHealth(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.looks++
	c.lookKeys = append(c.lookKeys, r.Header.Get("Authorization"))
	status, body := c.healthStatus, c.healthBody
	c.mu.Unlock()
	if status == hangsUp {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func (c *chatServer) forbidsRequests() bool {
	return c.healthStatus == http.StatusBadGateway || c.healthBody == otherResidentHealth ||
		c.healthBody == otherLoadingHealth || c.healthBody == unlistedHealth
}

func (c *chatServer) serveChat(w http.ResponseWriter, r *http.Request) {
	// The body is read to its end so that the server notices the client giving up.
	raw, err := io.ReadAll(r.Body)
	var body map[string]any
	if err != nil || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "unexpected", http.StatusTeapot)
		return
	}
	shade := c.shadeIn(body)

	c.mu.Lock()
	c.asked = append(c.asked, shade)
	c.bodies = append(c.bodies, body)
	c.keys = append(c.keys, r.Header.Get("Authorization"))
	c.underWay++
	c.mostAtOnce = max(c.mostAtOnce, c.underWay)
	if c.forbidsRequests() {
		c.forbidden++
	}
	reply, meet := c.reply, c.meet
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.underWay--
	}()

	meet(shade, r)
	if r.Context().Err() != nil {
		c.mu.Lock()
		c.takenBack++
		c.mu.Unlock()
		return
	}
	answer := reply(shade)
	if answer.status != 0 {
		http.Error(w, "no", answer.status)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{
		{"finish_reason": answer.finish, "message": map[string]any{"role": "assistant", "content": answer.content}},
	}})
}

func (c *chatServer) shadeIn(body map[string]any) int {
	content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	address := content[0].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	encoded, found := strings.CutPrefix(address, "data:image/jpeg;base64,")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if !found || err != nil {
		c.t.Errorf("a picture was not sent as a JPEG data address")
		return noSuchShade
	}
	picture, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		c.t.Errorf("what was sent is not a JPEG: %v", err)
		return noSuchShade
	}
	return shadeOf(picture)
}

func (c *chatServer) askedInOrder() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

func (c *chatServer) requestCount() int { return len(c.askedInOrder()) }

func (c *chatServer) lookCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.looks
}

// silenceIsATimeout reports a request the server drops as one that ran out of time, so that no
// test has to wait for a clock to see a timeout.
type silenceIsATimeout struct{}

func (silenceIsATimeout) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, context.DeadlineExceeded
	}
	return response, nil
}

func takeSilenceForATimeout(d *Describer) {
	d.client.http = &http.Client{Transport: silenceIsATimeout{}}
}

// together holds requests until so many are under way at once.
func together(t *testing.T, count int) func() {
	var mu sync.Mutex
	arrived := 0
	all := make(chan struct{})
	return func() {
		mu.Lock()
		if arrived++; arrived == count {
			close(all)
		}
		mu.Unlock()
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			t.Errorf("never %d requests at once", count)
		}
	}
}

// fakeClock moves only when the writer rests.
type fakeClock struct {
	mu     sync.Mutex
	at     time.Time
	rests  []time.Duration
	onRest func()
}

var (
	noonBefore = time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	elevenPM   = time.Date(2026, 6, 2, 23, 0, 0, 0, time.UTC)
)

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func (c *fakeClock) pause(_ context.Context, wait time.Duration, _ <-chan struct{}) {
	c.mu.Lock()
	c.at = c.at.Add(wait)
	c.rests = append(c.rests, wait)
	rested := c.onRest
	c.mu.Unlock()
	if rested != nil {
		rested()
	}
}

func (c *fakeClock) restsTaken() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.rests)
}

type describerSetting func(*config.Descriptions)

func atNight(cfg *config.Descriptions) { cfg.From, cfg.Until = "23:00", "07:00" }

func mayWake(cfg *config.Descriptions) { cfg.Wake = true }

func inLanguage(language string) describerSetting {
	return func(cfg *config.Descriptions) { cfg.Language = language }
}

// describer is one that works at any time and may not wake the server, unless set otherwise.
func (l *library) describer(server *chatServer, settings ...describerSetting) (*Describer, *fakeClock) {
	cfg := config.Descriptions{URL: server.URL, Model: "seeing-model", Language: "English", APIKey: "sk-secret"}
	for _, set := range settings {
		set(&cfg)
	}
	d := NewDescriber(DescriberOptions{Descriptions: cfg, Store: l.store})
	clock := &fakeClock{at: noonBefore}
	if cfg.From != "" {
		clock.at = elevenPM
	}
	d.now, d.pause = clock.now, clock.pause
	d.momentLater = func() time.Duration { return time.Second }
	d.lookAtCardsEach = time.Hour
	return d, clock
}

// numberedPictures backs up count pictures, newest first, the shade of each its number.
func numberedPictures(l *library, count int) {
	l.t.Helper()
	for shade := range count {
		l.add("item"+number(int64(shade)), shade)
	}
}

// oneRound runs one round, cut off once the writer has rested more often than it is allowed to.
func oneRound(d *Describer, clock *fakeClock, restsAllowed int) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rests := 0
	after := clock.onRest
	clock.onRest = func() {
		if rests++; rests > restsAllowed {
			cancel()
		}
		if after != nil {
			after()
		}
	}
	defer func() { clock.onRest = after }()
	d.round(ctx)
}

// runUntil runs the writer as the daemon does, until the clock reaches the moment given.
func runUntil(d *Describer, clock *fakeClock, moment time.Time) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopThere := func() {
		if !clock.now().Before(moment) {
			cancel()
		}
	}
	clock.onRest = stopThere
	defer func() { clock.onRest = nil }()
	d.Run(ctx)
}

func (l *library) described(key string) (store.PictureDescription, bool) {
	l.t.Helper()
	stored, found, err := l.store.Description(key)
	if err != nil {
		l.t.Fatal(err)
	}
	return stored, found
}

// descriptions counts what is stored under the describer's settings.
func (l *library) descriptions(d *Describer) store.ScanProgress {
	l.t.Helper()
	progress, err := l.store.DescriptionProgress(d.madeBy)
	if err != nil {
		l.t.Fatal(err)
	}
	return progress
}

func standing(t *testing.T, d *Describer) DescriberStatus {
	t.Helper()
	d.counts.forget()
	status, err := d.Status()
	if err != nil {
		t.Fatal(err)
	}
	return status
}

type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func captureLog(t *testing.T) *lockedBuffer {
	logged := &lockedBuffer{}
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return logged
}

func eventually(t *testing.T, happened func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !happened() {
		if time.Now().After(deadline) {
			t.Fatal("waited in vain")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
