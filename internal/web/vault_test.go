package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/store"
	"gpb/internal/vault"
)

const testVaultPass = "correct horse battery staple vault"

var recoveryKeyPattern = regexp.MustCompile(`id="vault-recovery-key">([^<]+)</code>`)

func newVaultTestServer(t *testing.T) (*Server, *recordedNotifications) {
	t.Helper()
	server, notes := testServer(t)
	server.inContainer = func() bool { return false }
	return server, notes
}

func makeMultipartUpload(t *testing.T, notes, tags string, files map[string][]byte) (string, *bytes.Buffer) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if notes != "" {
		if err := mw.WriteField("notes", notes); err != nil {
			t.Fatalf("writing notes field: %v", err)
		}
	}
	if tags != "" {
		if err := mw.WriteField("tags", tags); err != nil {
			t.Fatalf("writing tags field: %v", err)
		}
	}
	for name, content := range files {
		pw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("creating file part %s: %v", name, err)
		}
		if _, err := pw.Write(content); err != nil {
			t.Fatalf("writing file part %s: %v", name, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("closing multipart writer: %v", err)
	}
	return mw.FormDataContentType(), &body
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x % 256), uint8(y % 256), 120, 0xff})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encoding test jpeg: %v", err)
	}
	return buf.Bytes()
}

func doReq(handler http.Handler, req *http.Request, cookie *http.Cookie) *httptest.ResponseRecorder {
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func localGet(handler http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "127.0.0.1:43210"
	return doReq(handler, req, cookie)
}

func localPostForm(handler http.Handler, path string, values url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:43210"
	return doReq(handler, req, cookie)
}

func extractRecoveryKey(t *testing.T, body string) string {
	t.Helper()
	m := recoveryKeyPattern.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("expected recovery key in vault HTML, got none")
	}
	return strings.TrimSpace(m[1])
}

func TestVaultTransportGate(t *testing.T) {
	t.Run("plain non-localhost HTTP is blocked", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		handler := server.Handler()
		cookie := login(t, handler)

		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "192.168.1.50:54321"
		rec := doReq(handler, req, cookie)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "disabled over plain HTTP") {
			t.Fatalf("GET /vault over LAN HTTP: code=%d, expected blocked message", rec.Code)
		}

		postReq := httptest.NewRequest(http.MethodPost, "/vault/init", strings.NewReader(url.Values{
			"passphrase": {testVaultPass},
			"confirm":    {testVaultPass},
		}.Encode()))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.RemoteAddr = "192.168.1.50:54321"
		postRec := doReq(handler, postReq, cookie)
		if postRec.Code != http.StatusForbidden {
			t.Fatalf("POST /vault/init over LAN HTTP returned %d, want 403", postRec.Code)
		}
	})

	t.Run("direct HTTPS is allowed", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "192.168.1.50:54321"
		req.TLS = &tls.ConnectionState{}
		if !server.vaultTransportAllowed(req) {
			t.Fatal("expected direct HTTPS request to be allowed")
		}
	})

	t.Run("non-container direct loopback is allowed", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		server.inContainer = func() bool { return false }
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		if !server.vaultTransportAllowed(req) {
			t.Fatal("expected non-container direct loopback to be allowed")
		}
	})

	t.Run("container loopback with wildcard listen is blocked", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		server.cfg.Web.Listen = ":8080"
		server.inContainer = func() bool { return true }
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Host = "localhost:8080" // Host header must never bypass the check.
		if server.vaultTransportAllowed(req) {
			t.Fatal("expected container loopback with wildcard listen to be blocked")
		}
	})

	t.Run("container loopback with loopback listen is allowed", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		server.cfg.Web.Listen = "127.0.0.1:8080"
		server.inContainer = func() bool { return true }
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		if !server.vaultTransportAllowed(req) {
			t.Fatal("expected container loopback bound explicitly to 127.0.0.1 to be allowed")
		}
	})

	t.Run("X-Forwarded-Proto http on loopback is blocked", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("X-Forwarded-Proto", "http")
		if server.vaultTransportAllowed(req) {
			t.Fatal("expected X-Forwarded-Proto: http on loopback to be blocked")
		}
	})

	t.Run("X-Forwarded-For on loopback is blocked", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("X-Forwarded-For", "192.168.1.99")
		if server.vaultTransportAllowed(req) {
			t.Fatal("expected X-Forwarded-For on loopback to be blocked")
		}
	})

	t.Run("AllowHTTPUnlock opt-in allows plain HTTP", func(t *testing.T) {
		server, _ := newVaultTestServer(t)
		cfg, err := config.Load(server.cfg.DataDir())
		if err != nil {
			t.Fatalf("loading config: %v", err)
		}
		cfg.Vault.AllowHTTPUnlock = true
		if err := cfg.Save(); err != nil {
			t.Fatalf("saving config: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.RemoteAddr = "192.168.1.50:54321"
		if !server.vaultTransportAllowed(req) {
			t.Fatal("expected AllowHTTPUnlock=true to allow request")
		}
	})
}

func TestVaultFullWebLifecycle(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	// Reject weak passphrase.
	weak := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {"short"},
		"confirm":    {"short"},
	}, cookie)
	if weak.Code != http.StatusBadRequest {
		t.Fatalf("weak init passphrase returned %d, want 400", weak.Code)
	}

	// Reject reusing the web UI login password.
	reuse := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testPassword},
		"confirm":    {testPassword},
	}, cookie)
	if reuse.Code != http.StatusBadRequest || !strings.Contains(reuse.Body.String(), "different from your gpb web login password") {
		t.Fatalf("reused web password init returned %d, expected refusal message", reuse.Code)
	}

	// Initialize vault.
	initRec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie)
	if initRec.Code != http.StatusSeeOther {
		t.Fatalf("valid init returned %d, want 303; body=%s", initRec.Code, initRec.Body.String())
	}

	cfg, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("reloading config: %v", err)
	}
	if len(cfg.Vault.PinnedID) != 64 {
		t.Fatalf("expected pinned_id to be 64 hex chars, got %q", cfg.Vault.PinnedID)
	}

	// Recovery key is displayed once until acked.
	unlockedBody := localGet(handler, "/vault", cookie).Body.String()
	recoveryKey := extractRecoveryKey(t, unlockedBody)
	if len(recoveryKey) == 0 {
		t.Fatal("empty recovery key")
	}

	ackRec := localPostForm(handler, "/vault/recovery-ack", url.Values{}, cookie)
	if ackRec.Code != http.StatusSeeOther {
		t.Fatalf("recovery-ack returned %d, want 303", ackRec.Code)
	}
	afterAck := localGet(handler, "/vault", cookie).Body.String()
	if strings.Contains(afterAck, recoveryKey) {
		t.Fatal("recovery key was still displayed after recovery-ack")
	}

	// Lock vault.
	lockRec := localPostForm(handler, "/vault/lock", url.Values{}, cookie)
	if lockRec.Code != http.StatusSeeOther {
		t.Fatalf("lock returned %d, want 303", lockRec.Code)
	}
	lockedBody := localGet(handler, "/vault", cookie).Body.String()
	if !strings.Contains(lockedBody, "Seal files while locked") {
		t.Fatal("expected locked vault page to show seal-while-locked card")
	}

	// Seal while locked via multipart streaming upload.
	jpegBytes := makeTestJPEG(t, 64, 48)
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	htmlBytes := []byte(`<!doctype html><html><body><script>alert(2)</script></body></html>`)
	binaryBytes := bytes.Repeat([]byte("0123456789abcdef"), 100)

	ct, mpBody := makeMultipartUpload(t, "drop note", "inbox,test", map[string][]byte{
		"photo.jpg":  jpegBytes,
		"evil.svg":   svgBytes,
		"page.html":  htmlBytes,
		"stream.bin": binaryBytes,
	})
	sealReq := httptest.NewRequest(http.MethodPost, "/vault/seal", mpBody)
	sealReq.RemoteAddr = "127.0.0.1:43210"
	sealReq.Header.Set("Content-Type", ct)
	sealRec := doReq(handler, sealReq, cookie)
	if sealRec.Code != http.StatusSeeOther {
		t.Fatalf("seal while locked returned %d, want 303; body=%s", sealRec.Code, sealRec.Body.String())
	}

	// Locked verify should succeed without unlocking.
	vLockedRec := localPostForm(handler, "/vault/verify", url.Values{}, cookie)
	if vLockedRec.Code != http.StatusOK || !strings.Contains(vLockedRec.Body.String(), "All checks passed") {
		t.Fatalf("locked verify returned %d; expected pass message", vLockedRec.Code)
	}

	// Unlock absorbs sealed inbox items.
	unlockRec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {testVaultPass}}, cookie)
	if unlockRec.Code != http.StatusSeeOther {
		t.Fatalf("unlock returned %d, want 303", unlockRec.Code)
	}

	// Second web session must NOT see first session's unlocked vault.
	cookie2 := login(t, handler)
	body2 := localGet(handler, "/vault", cookie2).Body.String()
	if !strings.Contains(body2, "Seal files while locked") {
		t.Fatal("second web session accessed first session's unlocked vault")
	}

	// Find uploaded item IDs via session.
	sess, _, _, ok := server.vaultSessions.get(cookie.Value, 15*time.Minute)
	if !ok {
		t.Fatal("expected first session to be unlocked")
	}
	entries, err := sess.List()
	if err != nil {
		t.Fatalf("listing entries: %v", err)
	}
	byName := map[string]vault.Entry{}
	for _, e := range entries {
		byName[e.Filename] = e
	}
	for _, name := range []string{"photo.jpg", "evil.svg", "page.html", "stream.bin"} {
		if _, exists := byName[name]; !exists {
			t.Fatalf("missing absorbed item %s", name)
		}
	}

	// Thumb headers.
	thumbRec := localGet(handler, "/vault/thumb/"+byName["photo.jpg"].ID, cookie)
	if thumbRec.Code != http.StatusOK {
		t.Fatalf("GET /vault/thumb returned %d, want 200", thumbRec.Code)
	}
	if got := thumbRec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("thumb Cache-Control = %q, want no-store", got)
	}
	if got := thumbRec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("thumb Content-Type = %q, want image/jpeg", got)
	}

	// Safe inline headers for JPEG.
	jpgRec := localGet(handler, "/vault/file/"+byName["photo.jpg"].ID, cookie)
	if jpgRec.Code != http.StatusOK {
		t.Fatalf("GET /vault/file jpg returned %d, want 200", jpgRec.Code)
	}
	if got := jpgRec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("jpg Content-Type = %q, want image/jpeg", got)
	}
	if got := jpgRec.Header().Get("Content-Disposition"); got != "inline" {
		t.Errorf("jpg Content-Disposition = %q, want inline", got)
	}
	if got := jpgRec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("jpg Cache-Control = %q, want no-store", got)
	}
	if jpgRec.Header().Get("ETag") != "" {
		t.Errorf("vault file must never emit ETag, got %q", jpgRec.Header().Get("ETag"))
	}

	// XSS hardening: SVG and HTML MUST be forced to octet-stream + attachment + sandbox CSP.
	for _, dangerous := range []string{"evil.svg", "page.html"} {
		rec := localGet(handler, "/vault/file/"+byName[dangerous].ID, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /vault/file %s returned %d, want 200", dangerous, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("%s Content-Type = %q, want application/octet-stream", dangerous, got)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
			t.Errorf("%s Content-Disposition = %q, want attachment", dangerous, got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
			t.Errorf("%s CSP = %q, want sandbox", dangerous, got)
		}
	}

	// HTTP Range seeking on binary file.
	rangeReq := httptest.NewRequest(http.MethodGet, "/vault/file/"+byName["stream.bin"].ID, nil)
	rangeReq.RemoteAddr = "127.0.0.1:43210"
	rangeReq.Header.Set("Range", "bytes=10-25")
	rangeRec := doReq(handler, rangeReq, cookie)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET returned %d, want 206", rangeRec.Code)
	}
	if got := rangeRec.Body.Bytes(); !bytes.Equal(got, binaryBytes[10:26]) {
		t.Fatalf("Range GET bytes mismatch: got %q, want %q", got, binaryBytes[10:26])
	}

	// Update meta.
	metaRec := localPostForm(handler, "/vault/item/"+byName["photo.jpg"].ID+"/meta", url.Values{
		"notes": {"updated note"},
		"tags":  {"alpha, beta"},
	}, cookie)
	if metaRec.Code != http.StatusSeeOther {
		t.Fatalf("meta update returned %d, want 303", metaRec.Code)
	}
	filtered := localGet(handler, "/vault?q=updated&tag=beta", cookie).Body.String()
	if !strings.Contains(filtered, "photo.jpg") {
		t.Fatal("filter did not match updated metadata")
	}

	// Deep verify.
	vDeepRec := localPostForm(handler, "/vault/verify", url.Values{}, cookie)
	if vDeepRec.Code != http.StatusOK || !strings.Contains(vDeepRec.Body.String(), "deep check") {
		t.Fatalf("deep verify failed: code=%d", vDeepRec.Code)
	}

	// Delete item.
	delRec := localPostForm(handler, "/vault/item/"+byName["evil.svg"].ID+"/delete", url.Values{}, cookie)
	if delRec.Code != http.StatusSeeOther {
		t.Fatalf("delete returned %d, want 303", delRec.Code)
	}
	if localGet(handler, "/vault/file/"+byName["evil.svg"].ID, cookie).Code != http.StatusNotFound {
		t.Fatal("deleted item still accessible")
	}

	// Change passphrase.
	newPass := "another very strong vault passphrase"
	pwRec := localPostForm(handler, "/vault/passwd", url.Values{
		"old_passphrase": {testVaultPass},
		"new_passphrase": {newPass},
		"confirm":        {newPass},
	}, cookie)
	if pwRec.Code != http.StatusSeeOther {
		t.Fatalf("passwd returned %d, want 303; body=%s", pwRec.Code, pwRec.Body.String())
	}

	// Rotate recovery key.
	rotRec := localPostForm(handler, "/vault/rotate-recovery", url.Values{"passphrase": {newPass}}, cookie)
	if rotRec.Code != http.StatusSeeOther {
		t.Fatalf("rotate-recovery returned %d, want 303", rotRec.Code)
	}
	rotatedKey := extractRecoveryKey(t, localGet(handler, "/vault", cookie).Body.String())
	if rotatedKey == recoveryKey {
		t.Fatal("rotated recovery key matched the old key")
	}

	// Recover with rotated key.
	finalPass := "final recovered vault passphrase 123"
	localPostForm(handler, "/vault/lock", url.Values{}, cookie)
	recovRec := localPostForm(handler, "/vault/recover", url.Values{
		"recovery_key": {rotatedKey},
		"passphrase":   {finalPass},
		"confirm":      {finalPass},
	}, cookie)
	if recovRec.Code != http.StatusSeeOther {
		t.Fatalf("recover returned %d, want 303; body=%s", recovRec.Code, recovRec.Body.String())
	}

	// Logout locks and wipes vault session.
	logoutRec := localPostForm(handler, "/logout", url.Values{}, cookie)
	if logoutRec.Code != http.StatusSeeOther {
		t.Fatalf("logout returned %d, want 303", logoutRec.Code)
	}
	if _, _, _, stillOpen := server.vaultSessions.get(cookie.Value, 15*time.Minute); stillOpen {
		t.Fatal("vault session remained open after logout")
	}
}

func TestVaultIdleSweepAndLiveDoesNotExtendTTL(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	now := base
	server.vaultSessions.now = func() time.Time { return now }

	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("init returned %d", rec.Code)
	}

	// Advance 14 minutes and hit /live/nav — must NOT extend vault TTL.
	now = base.Add(14 * time.Minute)
	if rec := localGet(handler, "/live/nav?on=/photos", cookie); rec.Code != http.StatusOK {
		t.Fatalf("/live/nav returned %d", rec.Code)
	}

	// Advance past 15m default TTL and run sweep.
	now = base.Add(16 * time.Minute)
	if locked := server.vaultSessions.sweep(now); locked != 1 {
		t.Fatalf("sweep locked %d sessions, want 1", locked)
	}

	// Vault must now be locked.
	body := localGet(handler, "/vault", cookie).Body.String()
	if !strings.Contains(body, "Seal files while locked") {
		t.Fatal("expected vault to be locked after idle sweep")
	}
}

func TestVaultLockoutPersistsAcrossRestartAndNotifiesOnce(t *testing.T) {
	server, notes := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	cfg, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	v, _, guard := engine.VaultFor(cfg)
	_, _, vaultID, err := vault.Init(cfg.VaultDir(), testVaultPass, vault.WithGuard(guard))
	if err != nil {
		t.Fatalf("vault.Init: %v", err)
	}
	cfg.Vault.PinnedID = vaultID
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	// Pre-seed guard.json at 9 consecutive failures so the next wrong attempt triggers lockout.
	stBytes, _ := json.Marshal(vault.GuardState{
		ConsecutiveFailures: 9,
		UpdatedAt:           time.Now().UTC(),
	})
	if err := os.MkdirAll(cfg.VaultDataDir(), 0o700); err != nil {
		t.Fatalf("mkdir vault data dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.VaultDataDir(), "guard.json"), stBytes, 0o600); err != nil {
		t.Fatalf("writing guard.json: %v", err)
	}
	_ = v

	rec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {"wrong-passphrase-123"}}, cookie)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("10th failed unlock returned %d, want 429", rec.Code)
	}
	if got := notes.all(); len(got) != 1 || got[0] != "vault_lockout" {
		t.Fatalf("notifications = %v, want [vault_lockout]", got)
	}

	// Simulate restart with a new Server pointing at the same data dir & store.
	notes2 := &recordedNotifications{}
	server2 := NewServer(Deps{
		Config: cfg,
		Auth:   auth.NewManager(t.TempDir(), cfg.Browser),
		Reauth: &fakeLoginBrowser{},
		Store:  server.store,
		Runs:   &fakeRuns{},
		Notify: notes2.record,
	})
	server2.inContainer = func() bool { return false }
	handler2 := server2.Handler()
	rec2 := localPostForm(handler2, "/vault/unlock", url.Values{"passphrase": {testVaultPass}}, cookie)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("unlock after restart while locked out returned %d, want 429", rec2.Code)
	}
	if got := notes2.all(); len(got) != 0 {
		t.Fatalf("repeated attempt while already locked out fired notifications %v, want none", got)
	}
}

func TestVaultFromLibraryCopyAndMove(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	// Initialize vault first.
	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("init returned %d", rec.Code)
	}

	// Seed a backed-up photo in the pool and store.
	cfg, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	poolDir := cfg.PoolDir()
	if err := os.MkdirAll(poolDir, 0o700); err != nil {
		t.Fatalf("mkdir pool: %v", err)
	}
	jpegBytes := makeTestJPEG(t, 40, 30)
	jpegSum := sha256.Sum256(jpegBytes)
	jpegSHA := hex.EncodeToString(jpegSum[:])
	poolPath := filepath.Join(poolDir, "AF1QipVaultMove.jpg")
	if err := os.WriteFile(poolPath, jpegBytes, 0o600); err != nil {
		t.Fatalf("writing pool file: %v", err)
	}
	now := time.Now().UTC()
	item := store.MediaItem{
		MediaKey:   "AF1QipVaultMove",
		Filename:   "secret.jpg",
		CapturedAt: now,
		LocalPath:  poolPath,
		SizeBytes:  int64(len(jpegBytes)),
		SHA256:     jpegSHA,
	}
	if err := server.store.UpsertItem(item, now); err != nil {
		t.Fatalf("seeding item: %v", err)
	}
	if err := server.store.MarkDownloaded(item, now); err != nil {
		t.Fatalf("marking downloaded: %v", err)
	}
	if _, err := server.thumbs.Get(context.Background(), "AF1QipVaultMove", "https://example.invalid/thumb", staticThumbFetcher(jpegBytes)); err != nil {
		t.Fatalf("seeding cached thumb: %v", err)
	}

	// Verify /photos exposes data-vault-ready="1".
	photosHTML := localGet(handler, "/photos", cookie).Body.String()
	if !strings.Contains(photosHTML, `data-vault-ready="1"`) {
		t.Fatal("expected /photos to expose data-vault-ready=\"1\" when vault is initialized and transport is secure")
	}

	// Copy mode keeps the pool file.
	copyReq := httptest.NewRequest(http.MethodPost, "/vault/from-library", strings.NewReader(`{"media_key":"AF1QipVaultMove","mode":"copy"}`))
	copyReq.RemoteAddr = "127.0.0.1:43210"
	copyReq.Header.Set("Content-Type", "application/json")
	copyReq.Header.Set("Accept", "application/json")
	copyRec := doReq(handler, copyReq, cookie)
	if copyRec.Code != http.StatusOK {
		t.Fatalf("copy returned %d, want 200; body=%s", copyRec.Code, copyRec.Body.String())
	}
	var copyResp fromLibraryResponse
	if err := json.Unmarshal(copyRec.Body.Bytes(), &copyResp); err != nil || !copyResp.OK || copyResp.ItemID == "" {
		t.Fatalf("unexpected copy response: %+v err=%v", copyResp, err)
	}
	if _, err := os.Stat(poolPath); err != nil {
		t.Fatalf("copy mode removed pool file: %v", err)
	}

	// Move mode refuses with 409 while a run is active.
	runsOf(server).nowRunning("sync", runsOf(server).progress)
	moveBusyReq := httptest.NewRequest(http.MethodPost, "/vault/from-library", strings.NewReader(`{"media_key":"AF1QipVaultMove","mode":"move"}`))
	moveBusyReq.RemoteAddr = "127.0.0.1:43210"
	moveBusyReq.Header.Set("Content-Type", "application/json")
	moveBusyReq.Header.Set("Accept", "application/json")
	moveBusyRec := doReq(handler, moveBusyReq, cookie)
	if moveBusyRec.Code != http.StatusConflict {
		t.Fatalf("move while busy returned %d, want 409", moveBusyRec.Code)
	}

	// Move mode succeeds when idle, removes pool file + cached thumb + store row + records exclusion.
	runsOf(server).nowRunning("", runsOf(server).progress)
	moveReq := httptest.NewRequest(http.MethodPost, "/vault/from-library", strings.NewReader(`{"media_key":"AF1QipVaultMove","mode":"move"}`))
	moveReq.RemoteAddr = "127.0.0.1:43210"
	moveReq.Header.Set("Content-Type", "application/json")
	moveReq.Header.Set("Accept", "application/json")
	moveRec := doReq(handler, moveReq, cookie)
	if moveRec.Code != http.StatusOK {
		t.Fatalf("move when idle returned %d, want 200; body=%s", moveRec.Code, moveRec.Body.String())
	}
	var moveResp fromLibraryResponse
	if err := json.Unmarshal(moveRec.Body.Bytes(), &moveResp); err != nil || !moveResp.OK {
		t.Fatalf("unexpected move response: %+v err=%v", moveResp, err)
	}
	if !strings.Contains(moveResp.Notice, "Google Photos") {
		t.Errorf("move notice should mention upstream Google Photos copy, got %q", moveResp.Notice)
	}
	if _, err := os.Stat(poolPath); !os.IsNotExist(err) {
		t.Fatalf("move mode left pool file on disk (err=%v)", err)
	}
	if _, err := server.store.Item("AF1QipVaultMove"); err == nil {
		t.Fatal("move mode left store row behind")
	}
	if _, err := server.thumbs.Get(context.Background(), "AF1QipVaultMove", "https://example.invalid/thumb", failThumbFetcher{}); err == nil {
		t.Fatal("move mode left cached thumbnail behind")
	}
	_, exclusions, _ := engine.VaultFor(cfg)
	excluded, err := exclusions.IsExcluded("AF1QipVaultMove", jpegSHA)
	if err != nil || !excluded {
		t.Fatalf("move mode did not record exclusion (excluded=%v, err=%v)", excluded, err)
	}
}

func TestVaultSettingsPreservesHiddenFields(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	cfg, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	pinned := strings.Repeat("a", 64)
	cfg.Vault.Dir = filepath.Join(t.TempDir(), "custom-vault")
	cfg.Vault.PinnedID = pinned
	cfg.Vault.AllowHTTPUnlock = true
	if err := cfg.Save(); err != nil {
		t.Fatalf("saving config: %v", err)
	}

	form := validSettingsForm()
	form.Set("vault_auto_lock", "30m")
	rec := postForm(handler, "/settings", form, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving settings returned %d, want 303", rec.Code)
	}

	reloaded, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("reloading config: %v", err)
	}
	if reloaded.Vault.AutoLock.Duration != 30*time.Minute {
		t.Errorf("vault.auto_lock = %s, want 30m", reloaded.Vault.AutoLock.Duration)
	}
	if reloaded.Vault.PinnedID != pinned {
		t.Errorf("vault.pinned_id = %q, want %q", reloaded.Vault.PinnedID, pinned)
	}
	if reloaded.Vault.Dir != cfg.Vault.Dir {
		t.Errorf("vault.dir = %q, want %q", reloaded.Vault.Dir, cfg.Vault.Dir)
	}
	if !reloaded.Vault.AllowHTTPUnlock {
		t.Error("vault.allow_http_unlock was cleared on settings save")
	}
}

type staticThumbFetcher []byte

func (f staticThumbFetcher) Thumbnail(_ context.Context, _ string, w io.Writer) (int64, error) {
	n, err := w.Write(f)
	return int64(n), err
}

type failThumbFetcher struct{}

func (failThumbFetcher) Thumbnail(_ context.Context, _ string, _ io.Writer) (int64, error) {
	return 0, errors.New("not cached")
}

func TestVaultFormsDoNotLeakWebPassword(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("init returned %d", rec.Code)
	}

	cases := []struct {
		name string
		path string
		form url.Values
		want int
	}{
		{
			name: "init on initialized vault",
			path: "/vault/init",
			form: url.Values{
				"passphrase": {testPassword},
				"confirm":    {testPassword},
			},
			want: http.StatusConflict,
		},
		{
			name: "passwd with wrong old passphrase",
			path: "/vault/passwd",
			form: url.Values{
				"old_passphrase": {"not-the-vault-passphrase"},
				"new_passphrase": {testPassword},
				"confirm":        {testPassword},
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "recover with wrong recovery key",
			path: "/vault/recover",
			form: url.Values{
				"recovery_key": {"INVALID-RECOVERY-KEY"},
				"passphrase":   {testPassword},
				"confirm":      {testPassword},
			},
			want: http.StatusUnauthorized,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := localPostForm(handler, tc.path, tc.form, cookie)
			if rec.Code != tc.want {
				t.Fatalf("%s returned %d, want %d", tc.path, rec.Code, tc.want)
			}
			body := strings.ToLower(rec.Body.String())
			if strings.Contains(body, "web login password") || strings.Contains(body, "different from your gpb") {
				t.Fatalf("%s leaked that submitted passphrase matched the web login password", tc.path)
			}
		})
	}
}

func TestVaultMissingHeaderState(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("init returned %d", rec.Code)
	}

	cfg, err := config.Load(server.cfg.DataDir())
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	indexPath := filepath.Join(cfg.VaultDir(), "index.gpbv")
	origIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index.gpbv: %v", err)
	}
	if err := os.Remove(filepath.Join(cfg.VaultDir(), "vault.json")); err != nil {
		t.Fatalf("remove vault.json: %v", err)
	}

	page := localGet(handler, "/vault", cookie)
	if !strings.Contains(page.Body.String(), "Vault header is missing") {
		t.Fatalf("expected missing_header warning on GET /vault")
	}

	// POST /vault/init with the web password must return 409 without leaking web password match
	// and without overwriting index.gpbv.
	initRec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testPassword},
		"confirm":    {testPassword},
	}, cookie)
	if initRec.Code != http.StatusConflict {
		t.Fatalf("POST /vault/init returned %d, want 409", initRec.Code)
	}
	if strings.Contains(strings.ToLower(initRec.Body.String()), "web login password") {
		t.Fatal("POST /vault/init leaked web login password match when header was missing")
	}
	afterIndex, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(afterIndex, origIndex) {
		t.Fatal("index.gpbv was overwritten or deleted")
	}
}

func TestVaultCredentialChangesLockOtherSessions(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie1 := login(t, handler)
	cookie2 := login(t, handler)

	initRec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie1)
	if initRec.Code != http.StatusSeeOther {
		t.Fatalf("init returned %d", initRec.Code)
	}
	recKey := extractRecoveryKey(t, localGet(handler, "/vault", cookie1).Body.String())

	unlockOther := func() {
		t.Helper()
		rec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {testVaultPass}}, cookie2)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("unlock cookie2 returned %d", rec.Code)
		}
	}
	isUnlocked := func(c *http.Cookie) bool {
		_, _, _, ok := server.vaultSessions.get(c.Value, time.Minute)
		return ok
	}

	// 1. Change passphrase locks cookie2.
	unlockOther()
	newPass := "another-strong-vault-passphrase-1"
	if rec := localPostForm(handler, "/vault/passwd", url.Values{
		"old_passphrase": {testVaultPass},
		"new_passphrase": {newPass},
		"confirm":        {newPass},
	}, cookie1); rec.Code != http.StatusSeeOther {
		t.Fatalf("passwd returned %d", rec.Code)
	}
	if isUnlocked(cookie2) {
		t.Fatal("expected other session to be locked after /vault/passwd")
	}

	// 2. Rotate recovery locks cookie2.
	if rec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {newPass}}, cookie2); rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock cookie2 after passwd returned %d", rec.Code)
	}
	if rec := localPostForm(handler, "/vault/rotate-recovery", url.Values{"passphrase": {newPass}}, cookie1); rec.Code != http.StatusSeeOther {
		t.Fatalf("rotate-recovery returned %d", rec.Code)
	}
	if isUnlocked(cookie2) {
		t.Fatal("expected other session to be locked after /vault/rotate-recovery")
	}

	// 3. Recovery reset locks cookie2.
	newRecKey := extractRecoveryKey(t, localGet(handler, "/vault", cookie1).Body.String())
	if newRecKey == recKey {
		t.Fatal("expected recovery key to change on rotation")
	}
	if rec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {newPass}}, cookie2); rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock cookie2 after rotate returned %d", rec.Code)
	}
	if rec := localPostForm(handler, "/vault/recover", url.Values{
		"recovery_key": {newRecKey},
		"passphrase":   {testVaultPass},
		"confirm":      {testVaultPass},
	}, cookie1); rec.Code != http.StatusSeeOther {
		t.Fatalf("recover returned %d", rec.Code)
	}
	if isUnlocked(cookie2) {
		t.Fatal("expected other session to be locked after /vault/recover")
	}
}

func TestSanitizeUploadFilenameBlocksTraversal(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"..", "upload"},
		{"foo/..", "upload"},
		{".\n.", "upload"},
		{"../../etc/passwd", "passwd"},
		{"", "upload"},
		{`a\b\..`, "upload"},
		{"  ..  ", "upload"},
		{"foo/.. ", "upload"},
		{"  \t\r\n  ", "upload"},
		{".", "upload"},
		{"/", "upload"},
		{`dir\"bad'name.jpg`, "badname.jpg"},
		{"photo.jpg", "photo.jpg"},
	}
	for _, tc := range cases {
		got := sanitizeUploadFilename(tc.in)
		if got != tc.want {
			t.Errorf("sanitizeUploadFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got == ".." || strings.ContainsAny(got, `/\"'`) {
			t.Errorf("sanitizeUploadFilename(%q) produced unsafe output %q", tc.in, got)
		}
	}
}

func TestVaultHTMLMetadataOrderingAndAlbumFilterPreservation(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	// Init vault (unlocked).
	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("vault init returned %d", rec.Code)
	}

	// Create album and upload a file so toolbar + album select render.
	if rec := localPostForm(handler, "/vault/albums", url.Values{
		"name": {"Receipts"},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("create vault album returned %d", rec.Code)
	}
	vaultHTML := localGet(handler, "/vault", cookie).Body.String()
	// Extract album id from /vault?album=<id>.
	marker := `/vault?album=`
	idx := strings.Index(vaultHTML, marker)
	if idx < 0 {
		t.Fatalf("expected album link in /vault HTML")
	}
	rest := vaultHTML[idx+len(marker):]
	end := strings.IndexAny(rest, `"'&`)
	albumID := rest[:end]

	ct, body := makeMultipartWithAlbum(t, albumID, "n", "t", map[string][]byte{
		"receipt.txt": []byte("hello"),
	})
	upReq := httptest.NewRequest(http.MethodPost, "/vault/upload", body)
	upReq.RemoteAddr = "127.0.0.1:54321"
	upReq.Header.Set("Content-Type", ct)
	upReq.AddCookie(cookie)
	upRec := httptest.NewRecorder()
	handler.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusSeeOther {
		t.Fatalf("vault upload returned %d: %s", upRec.Code, upRec.Body.String())
	}

	// Unlocked page with album filter active.
	unlockedHTML := localGet(handler, "/vault?album="+url.QueryEscape(albumID), cookie).Body.String()
	albumIdx := strings.Index(unlockedHTML, `name="album_id"`)
	notesIdx := strings.Index(unlockedHTML, `id="vault-upload-notes"`)
	tagsIdx := strings.Index(unlockedHTML, `id="vault-upload-tags"`)
	filesIdx := strings.Index(unlockedHTML, `id="vault-upload-files"`)
	if albumIdx < 0 || notesIdx < 0 || tagsIdx < 0 || filesIdx < 0 {
		t.Fatalf("missing upload form fields: album=%d notes=%d tags=%d files=%d", albumIdx, notesIdx, tagsIdx, filesIdx)
	}
	if !(albumIdx < filesIdx && notesIdx < filesIdx && tagsIdx < filesIdx) {
		t.Fatalf("expected album_id, notes, tags before files in unlocked upload form DOM (album=%d notes=%d tags=%d files=%d)", albumIdx, notesIdx, tagsIdx, filesIdx)
	}

	// Kind tabs preserve album param and search form carries hidden album input.
	for _, kind := range []string{"all", "photo", "video", "file"} {
		want := `href="/vault?kind=` + kind + `&amp;album=` + albumID
		wantRaw := `href="/vault?kind=` + kind + `&album=` + albumID
		if !strings.Contains(unlockedHTML, want) && !strings.Contains(unlockedHTML, wantRaw) {
			t.Errorf("expected kind tab %q to preserve album=%s", kind, albumID)
		}
	}
	wantHidden := `<input type="hidden" name="album" value="` + albumID + `">`
	if !strings.Contains(unlockedHTML, wantHidden) {
		t.Errorf("expected search form to carry hidden album input %s", wantHidden)
	}

	// Locked seal form also places notes & tags before files in DOM.
	if rec := localPostForm(handler, "/vault/lock", url.Values{}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("lock returned %d", rec.Code)
	}
	lockedHTML := localGet(handler, "/vault", cookie).Body.String()
	sNotesIdx := strings.Index(lockedHTML, `id="vault-seal-notes"`)
	sTagsIdx := strings.Index(lockedHTML, `id="vault-seal-tags"`)
	sFilesIdx := strings.Index(lockedHTML, `id="vault-seal-files"`)
	if sNotesIdx < 0 || sTagsIdx < 0 || sFilesIdx < 0 {
		t.Fatalf("missing seal form fields: notes=%d tags=%d files=%d", sNotesIdx, sTagsIdx, sFilesIdx)
	}
	if !(sNotesIdx < sFilesIdx && sTagsIdx < sFilesIdx) {
		t.Fatalf("expected notes and tags before files in locked seal form DOM (notes=%d tags=%d files=%d)", sNotesIdx, sTagsIdx, sFilesIdx)
	}
	if !strings.Contains(unlockedHTML, `id="vault-upload-dir"`) || !strings.Contains(unlockedHTML, `data-dropzone-dir-input`) || !strings.Contains(unlockedHTML, `webkitdirectory`) {
		t.Fatalf("expected unlocked form to include folder picker input with webkitdirectory")
	}
	if !strings.Contains(lockedHTML, `id="vault-seal-dir"`) || !strings.Contains(lockedHTML, `data-dropzone-mode="seal"`) {
		t.Fatalf("expected locked form to include folder picker input and data-dropzone-mode=seal")
	}
}

type uploadTestPart struct {
	relPath  string
	filename string
	body     []byte
}

func makeMultipartWithRelPaths(t *testing.T, albumID, notes, tags string, parts []uploadTestPart) (string, *bytes.Buffer) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if albumID != "" {
		if err := mw.WriteField("album_id", albumID); err != nil {
			t.Fatalf("writing album_id: %v", err)
		}
	}
	if notes != "" {
		if err := mw.WriteField("notes", notes); err != nil {
			t.Fatalf("writing notes: %v", err)
		}
	}
	if tags != "" {
		if err := mw.WriteField("tags", tags); err != nil {
			t.Fatalf("writing tags: %v", err)
		}
	}
	for _, p := range parts {
		if p.relPath != "" {
			if err := mw.WriteField("relative_path", p.relPath); err != nil {
				t.Fatalf("writing relative_path %q: %v", p.relPath, err)
			}
		}
		pw, err := mw.CreateFormFile("files", p.filename)
		if err != nil {
			t.Fatalf("creating file part %q: %v", p.filename, err)
		}
		if _, err := pw.Write(p.body); err != nil {
			t.Fatalf("writing file part %q: %v", p.filename, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("closing multipart writer: %v", err)
	}
	return mw.FormDataContentType(), &body
}

func TestVaultDirectoryUploadWebAndSeal(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	if rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("vault init returned %d", rec.Code)
	}

	sess, _, _, ok := server.vaultSessions.get(cookie.Value, 15*time.Minute)
	if !ok {
		t.Fatal("expected unlocked vault session")
	}
	dropdownAlbum, err := sess.CreateAlbum("Dropdown Album")
	if err != nil {
		t.Fatalf("CreateAlbum dropdown: %v", err)
	}
	existingTrip, err := sess.CreateAlbum("Trip")
	if err != nil {
		t.Fatalf("CreateAlbum Trip: %v", err)
	}

	// Unlocked upload with nested folders, loose file, OS junk, dropdown album_id, and existing album reuse.
	ct, body := makeMultipartWithRelPaths(t, dropdownAlbum.ID, "folder note", "travel", []uploadTestPart{
		{relPath: "trip/root.jpg", filename: "root.jpg", body: makeTestJPEG(t, 16, 16)},
		{relPath: "Trip/Day 1/day1.txt", filename: "day1.txt", body: []byte("day one")},
		{relPath: "Trip/.DS_Store", filename: ".DS_Store", body: []byte("junk")},
		{relPath: "Trip/__MACOSX/._day1.txt", filename: "._day1.txt", body: []byte("junk")},
		{filename: "loose.txt", body: []byte("loose file")},
	})
	req := httptest.NewRequest(http.MethodPost, "/vault/upload", body)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("Content-Type", ct)
	rec := doReq(handler, req, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("vault directory upload returned %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "3+files") || !strings.Contains(loc, "2+folder+albums") {
		t.Fatalf("unexpected upload redirect notice: %q", loc)
	}

	albums, err := sess.ListAlbums()
	if err != nil {
		t.Fatalf("ListAlbums: %v", err)
	}
	byName := make(map[string]vault.VaultAlbum, len(albums))
	for _, a := range albums {
		byName[a.Name] = a
	}
	if _, ok := byName["Trip / Day 1"]; !ok {
		t.Fatalf("expected auto-created album 'Trip / Day 1', got %+v", albums)
	}
	if len(albums) != 3 {
		t.Fatalf("expected exactly 3 albums (Dropdown Album, Trip, Trip / Day 1), got %+v", albums)
	}

	entries, err := sess.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 items (junk skipped), got %+v", entries)
	}
	byFile := make(map[string]vault.Entry, len(entries))
	for _, e := range entries {
		byFile[e.Filename] = e
	}
	if got := byFile["root.jpg"].AlbumIDs; len(got) != 2 || got[0] != dropdownAlbum.ID || got[1] != existingTrip.ID {
		t.Fatalf("root.jpg album IDs = %v, want [%s %s]", got, dropdownAlbum.ID, existingTrip.ID)
	}
	if got := byFile["day1.txt"].AlbumIDs; len(got) != 2 || got[0] != dropdownAlbum.ID || got[1] != byName["Trip / Day 1"].ID {
		t.Fatalf("day1.txt album IDs = %v, want [%s %s]", got, dropdownAlbum.ID, byName["Trip / Day 1"].ID)
	}
	if got := byFile["loose.txt"].AlbumIDs; len(got) != 1 || got[0] != dropdownAlbum.ID {
		t.Fatalf("loose.txt album IDs = %v, want [%s] (relative_path must not leak)", got, dropdownAlbum.ID)
	}

	// Non-JS fallback: raw filename with folder path creates album, traversal does not.
	ct2, body2 := makeMultipartWithRelPaths(t, "", "", "", []uploadTestPart{
		{filename: "Roadtrip/Stop 1/map.txt", body: []byte("map")},
		{filename: "../../etc/passwd", body: []byte("not-etc-passwd")},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/vault/upload", body2)
	req2.RemoteAddr = "127.0.0.1:43210"
	req2.Header.Set("Content-Type", ct2)
	rec2 := doReq(handler, req2, cookie)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("non-JS fallback upload returned %d: %s", rec2.Code, rec2.Body.String())
	}
	if loc2 := rec2.Header().Get("Location"); !strings.Contains(loc2, "1+folder+album") || strings.Contains(loc2, "Roadtrip") {
		t.Fatalf("expected single folder album notice without leaking album name, got %q", loc2)
	}
	albums2, _ := sess.ListAlbums()
	roadtripID := ""
	for _, a := range albums2 {
		if a.Name == "Roadtrip / Stop 1" {
			roadtripID = a.ID
		}
	}
	if roadtripID == "" {
		t.Fatalf("expected 'Roadtrip / Stop 1' album from raw filename, got %+v", albums2)
	}
	entries2, _ := sess.List()
	for _, e := range entries2 {
		if e.Filename == "map.txt" && (len(e.AlbumIDs) != 1 || e.AlbumIDs[0] != roadtripID) {
			t.Fatalf("map.txt AlbumIDs = %v, want [%s]", e.AlbumIDs, roadtripID)
		}
		if e.Filename == "passwd" && len(e.AlbumIDs) != 0 {
			t.Fatalf("traversal upload passwd should have no albums, got %v", e.AlbumIDs)
		}
	}

	// Locked seal with relative_path -> unlock -> album auto-created and populated.
	if rec := localPostForm(handler, "/vault/lock", url.Values{}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("lock returned %d", rec.Code)
	}
	ct3, body3 := makeMultipartWithRelPaths(t, "", "sealed", "", []uploadTestPart{
		{relPath: "Winter/Cabin/fire.txt", filename: "fire.txt", body: []byte("warm")},
		{relPath: "Winter/Cabin/Thumbs.db", filename: "Thumbs.db", body: []byte("junk")},
	})
	req3 := httptest.NewRequest(http.MethodPost, "/vault/seal", body3)
	req3.RemoteAddr = "127.0.0.1:43210"
	req3.Header.Set("Content-Type", ct3)
	rec3 := doReq(handler, req3, cookie)
	if rec3.Code != http.StatusSeeOther {
		t.Fatalf("vault seal returned %d: %s", rec3.Code, rec3.Body.String())
	}
	if loc3 := rec3.Header().Get("Location"); !strings.Contains(loc3, "1+file") || !strings.Contains(loc3, "1+folder+album") || strings.Contains(loc3, "Winter") {
		t.Fatalf("expected seal redirect notice without leaking album name, got %q", loc3)
	}
	if rec := localPostForm(handler, "/vault/unlock", url.Values{"passphrase": {testVaultPass}}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("unlock returned %d", rec.Code)
	}
	sess2, _, _, ok := server.vaultSessions.get(cookie.Value, 15*time.Minute)
	if !ok {
		t.Fatal("expected unlocked session after unlock")
	}
	albums3, _ := sess2.ListAlbums()
	winterID := ""
	for _, a := range albums3 {
		if a.Name == "Winter / Cabin" {
			winterID = a.ID
		}
	}
	if winterID == "" {
		t.Fatalf("expected 'Winter / Cabin' album after unlock, got %+v", albums3)
	}
	entries3, _ := sess2.List()
	foundFire := false
	for _, e := range entries3 {
		if e.Filename == "Thumbs.db" {
			t.Fatalf("Thumbs.db inside folder should have been skipped")
		}
		if e.Filename == "fire.txt" {
			foundFire = true
			if len(e.AlbumIDs) != 1 || e.AlbumIDs[0] != winterID {
				t.Fatalf("fire.txt AlbumIDs = %v, want [%s]", e.AlbumIDs, winterID)
			}
		}
	}
	if !foundFire {
		t.Fatalf("expected fire.txt after unlock")
	}

	// If the vault session locks before any file is sealed during /vault/upload, return 403
	// instead of falsely redirecting as if files were saved in the inbox.
	sess2.Lock()
	ct4, body4 := makeMultipartWithRelPaths(t, "", "", "", []uploadTestPart{
		{relPath: "Late/miss.txt", filename: "miss.txt", body: []byte("missed")},
	})
	req4 := httptest.NewRequest(http.MethodPost, "/vault/upload", body4)
	req4.RemoteAddr = "127.0.0.1:43210"
	req4.Header.Set("Content-Type", ct4)
	rec4 := doReq(handler, req4, cookie)
	if rec4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when vault session locked before sealing any file, got %d: %s", rec4.Code, rec4.Body.String())
	}
	if strings.Contains(rec4.Body.String(), "sealed into the vault inbox") {
		t.Fatalf("expected honest error when 0 files were sealed, got: %s", rec4.Body.String())
	}
}
