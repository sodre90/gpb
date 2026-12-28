package web

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpb/internal/store"
	"gpb/internal/syncer"
)

func apiRequest(handler http.Handler, method, path, token string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = "127.0.0.1:54321"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func apiJSON(handler http.Handler, method, path, token string, payload any) *httptest.ResponseRecorder {
	var body io.Reader
	ct := ""
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
		ct = "application/json"
	}
	return apiRequest(handler, method, path, token, body, ct)
}

func makeMultipartWithAlbum(t *testing.T, albumID, notes, tags string, files map[string][]byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if albumID != "" {
		_ = mw.WriteField("album_id", albumID)
	}
	if notes != "" {
		_ = mw.WriteField("notes", notes)
	}
	if tags != "" {
		_ = mw.WriteField("tags", tags)
	}
	for name, content := range files {
		pw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = pw.Write(content)
	}
	_ = mw.Close()
	return mw.FormDataContentType(), &buf
}

func readZipNames(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("reading zip: %v", err)
	}
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		out[f.Name] = data
	}
	return out
}

func TestMobileAPIFullLifecycleAndVaultIsolation(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()

	// Unauthenticated API call returns JSON 401 (never HTML redirect).
	unauth := apiJSON(handler, http.MethodGet, "/api/v1/status", "", nil)
	if unauth.Code != http.StatusUnauthorized || !strings.Contains(unauth.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 401, got %d (%s): %s", unauth.Code, unauth.Header().Get("Content-Type"), unauth.Body.String())
	}

	// Login with Bearer token.
	loginRec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil || loginResp.Token == "" {
		t.Fatalf("unexpected login response: %s", loginRec.Body.String())
	}
	token := loginResp.Token

	// Second session for cross-session vault isolation verification.
	login2 := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	var login2Resp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(login2.Body.Bytes(), &login2Resp)
	token2 := login2Resp.Token

	// Status endpoint works via Bearer token.
	statusRec := apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status failed: %d %s", statusRec.Code, statusRec.Body.String())
	}

	// Create local album.
	createAlbumRec := apiJSON(handler, http.MethodPost, "/api/v1/albums", token, map[string]string{"title": "Local Trip"})
	if createAlbumRec.Code != http.StatusCreated {
		t.Fatalf("create local album failed: %d %s", createAlbumRec.Code, createAlbumRec.Body.String())
	}
	var localAlbum apiAlbum
	_ = json.Unmarshal(createAlbumRec.Body.Bytes(), &localAlbum)
	if !localAlbum.IsLocal || localAlbum.Title != "Local Trip" {
		t.Fatalf("unexpected local album: %+v", localAlbum)
	}

	// Upload two JPEGs (same filename to exercise ZIP deduplication).
	jpegBytes := makeTestJPEG(t, 64, 48)
	ct, body := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{
		"photo.jpg": jpegBytes,
	})
	up1 := apiRequest(handler, http.MethodPost, "/api/v1/albums/"+localAlbum.ID+"/upload", token, body, ct)
	if up1.Code != http.StatusCreated {
		t.Fatalf("upload 1 failed: %d %s", up1.Code, up1.Body.String())
	}
	ct2, body2 := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{
		"photo.jpg": jpegBytes,
	})
	up2 := apiRequest(handler, http.MethodPost, "/api/v1/albums/"+localAlbum.ID+"/upload", token, body2, ct2)
	if up2.Code != http.StatusCreated {
		t.Fatalf("upload 2 failed: %d %s", up2.Code, up2.Body.String())
	}

	// Local album cover serves JPEG without asking Google.
	coverRec := apiRequest(handler, http.MethodGet, "/album/"+localAlbum.ID+"/cover", token, nil, "")
	if coverRec.Code != http.StatusOK || coverRec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("local album cover failed: %d %s", coverRec.Code, coverRec.Header().Get("Content-Type"))
	}

	// Streaming album ZIP download.
	zipRec := apiRequest(handler, http.MethodGet, "/api/v1/albums/"+localAlbum.ID+"/download", token, nil, "")
	if zipRec.Code != http.StatusOK || !strings.Contains(zipRec.Header().Get("Content-Type"), "application/zip") {
		t.Fatalf("album zip failed: %d %s", zipRec.Code, zipRec.Header().Get("Content-Type"))
	}
	zipFiles := readZipNames(t, zipRec.Body.Bytes())
	if len(zipFiles) != 2 {
		t.Fatalf("expected 2 deduplicated files in local album zip, got %d", len(zipFiles))
	}

	// Web UI renders local album on /albums and /album/{id}.
	albumsHTML := apiRequest(handler, http.MethodGet, "/albums", token, nil, "").Body.String()
	if !strings.Contains(albumsHTML, "Local Trip") || !strings.Contains(albumsHTML, "Create local album") {
		t.Fatal("expected local album controls and row on /albums")
	}
	albumHTML := apiRequest(handler, http.MethodGet, "/album/"+localAlbum.ID, token, nil, "").Body.String()
	if !strings.Contains(albumHTML, "Download album (.zip)") || !strings.Contains(albumHTML, "Upload photos") {
		t.Fatal("expected download and upload controls on local /album/{id}")
	}

	// Vault init via API.
	initRec := apiJSON(handler, http.MethodPost, "/api/v1/vault/init", token, map[string]string{
		"passphrase": testVaultPass,
		"confirm":    testVaultPass,
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("vault init failed: %d %s", initRec.Code, initRec.Body.String())
	}

	// Cross-session isolation: token2 MUST see vault as locked.
	vStatus2 := apiJSON(handler, http.MethodGet, "/api/v1/vault/status", token2, nil)
	if !strings.Contains(vStatus2.Body.String(), `"unlocked":false`) {
		t.Fatalf("expected token2 to see vault locked, got %s", vStatus2.Body.String())
	}
	if rec := apiJSON(handler, http.MethodGet, "/api/v1/vault/items", token2, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for locked session token2, got %d", rec.Code)
	}

	// Create encrypted vault album.
	vaRec := apiJSON(handler, http.MethodPost, "/api/v1/vault/albums", token, map[string]string{"name": "Secret Scans"})
	if vaRec.Code != http.StatusCreated {
		t.Fatalf("create vault album failed: %d %s", vaRec.Code, vaRec.Body.String())
	}
	var va apiVaultAlbum
	_ = json.Unmarshal(vaRec.Body.Bytes(), &va)

	// Upload photo directly into vault album while unlocked.
	vct, vbody := makeMultipartWithAlbum(t, va.ID, "secret note", "scan", map[string][]byte{
		"id.jpg": jpegBytes,
	})
	vUpRec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, vbody, vct)
	if vUpRec.Code != http.StatusCreated {
		t.Fatalf("vault upload failed: %d %s", vUpRec.Code, vUpRec.Body.String())
	}

	// Seal another file into the vault album while LOCKED (using token2).
	sct, sbody := makeMultipartWithAlbum(t, va.ID, "sealed note", "", map[string][]byte{
		"sealed.txt": []byte("sealed-content"),
	})
	sealRec := apiRequest(handler, http.MethodPost, "/api/v1/vault/seal", token2, sbody, sct)
	if sealRec.Code != http.StatusCreated {
		t.Fatalf("vault seal failed: %d %s", sealRec.Code, sealRec.Body.String())
	}

	// Listing items with album_id absorbs inbox item and returns both.
	listRec := apiJSON(handler, http.MethodGet, "/api/v1/vault/items?album_id="+va.ID, token, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("vault items failed: %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items  []apiVaultItem  `json:"items"`
		Albums []apiVaultAlbum `json:"albums"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 2 {
		t.Fatalf("expected 2 items in vault album (uploaded + sealed), got %d: %s", len(listResp.Items), listRec.Body.String())
	}

	// Web UI /vault renders Vault albums shelf cleanly.
	vaultHTML := apiRequest(handler, http.MethodGet, "/vault", token, nil, "").Body.String()
	if !strings.Contains(vaultHTML, "Secret Scans") || !strings.Contains(vaultHTML, "Download (.zip)") {
		t.Fatal("expected vault album card and download link on /vault")
	}

	// Vault album streaming decrypted ZIP download with Cache-Control: no-store.
	vZipRec := apiRequest(handler, http.MethodGet, "/api/v1/vault/albums/"+va.ID+"/download", token, nil, "")
	if vZipRec.Code != http.StatusOK {
		t.Fatalf("vault album zip failed: %d %s", vZipRec.Code, vZipRec.Body.String())
	}
	if !strings.Contains(vZipRec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control: no-store on vault album zip, got %q", vZipRec.Header().Get("Cache-Control"))
	}
	vZipFiles := readZipNames(t, vZipRec.Body.Bytes())
	if string(vZipFiles["sealed.txt"]) != "sealed-content" || !bytes.Equal(vZipFiles["id.jpg"], jpegBytes) {
		t.Fatalf("unexpected decrypted zip contents: keys=%v", len(vZipFiles))
	}

	// Lock & logout.
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/vault/lock", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("vault lock failed: %d", rec.Code)
	}
	if rec := apiJSON(handler, http.MethodGet, "/api/v1/vault/items", token, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 after vault lock, got %d", rec.Code)
	}
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/logout", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", rec.Code)
	}
	if rec := apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", rec.Code)
	}
}

func TestAPISecurityAndCorrectnessRegressions(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()

	// POST /api/v1/login must set Cache-Control: no-store.
	loginRec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	if !strings.Contains(loginRec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control: no-store on /api/v1/login, got %q", loginRec.Header().Get("Cache-Control"))
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp.Token

	// GET /api/v1/albums/library/download must return 400.
	libZip := apiRequest(handler, http.MethodGet, "/api/v1/albums/library/download", token, nil, "")
	if libZip.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for library zip download, got %d: %s", libZip.Code, libZip.Body.String())
	}

	// Local album sync mode web handlers must return HTTP 400.
	createRec := apiJSON(handler, http.MethodPost, "/api/v1/albums", token, map[string]string{"title": "Local Only"})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create local album failed: %d", createRec.Code)
	}
	var localAlbum apiAlbum
	_ = json.Unmarshal(createRec.Body.Bytes(), &localAlbum)

	cookie := &http.Cookie{Name: server.sessionCookieName(), Value: token}
	modeRec := localPostForm(handler, "/album/"+localAlbum.ID+"/mode", url.Values{"mode": {"none"}}, cookie)
	if modeRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /album/{local}/mode returned %d, want 400", modeRec.Code)
	}

	gridModeRec := localPostForm(handler, "/album/"+localAlbum.ID+"/grid-mode", url.Values{"mode": {"none"}}, cookie)
	if gridModeRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /album/{local}/grid-mode returned %d, want 400", gridModeRec.Code)
	}

	// Upload two files, delete one from disk, and verify ZIP omits central directory (not valid zip).
	jpegBytes := makeTestJPEG(t, 32, 32)
	ct, body := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{
		"one.jpg": jpegBytes,
		"two.jpg": jpegBytes,
	})
	upRec := apiRequest(handler, http.MethodPost, "/api/v1/albums/"+localAlbum.ID+"/upload", token, body, ct)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d %s", upRec.Code, upRec.Body.String())
	}
	items, err := server.store.DownloadedInAlbum(localAlbum.ID)
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 items, got %d (err=%v)", len(items), err)
	}
	if err := os.Remove(items[1].LocalPath); err != nil {
		t.Fatalf("remove second file: %v", err)
	}
	brokenZip := apiRequest(handler, http.MethodGet, "/api/v1/albums/"+localAlbum.ID+"/download", token, nil, "")
	if _, err := zip.NewReader(bytes.NewReader(brokenZip.Body.Bytes()), int64(brokenZip.Body.Len())); err == nil {
		t.Fatalf("expected truncated album ZIP without central directory when entry open fails, but zip.NewReader succeeded")
	}

	// Vault init, upload two files with distinct timestamps, and check newest-first sorting.
	initRec := apiJSON(handler, http.MethodPost, "/api/v1/vault/init", token, map[string]string{
		"passphrase": testVaultPass,
		"confirm":    testVaultPass,
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("vault init failed: %d %s", initRec.Code, initRec.Body.String())
	}
	vct1, vbody1 := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"older.txt": []byte("1")})
	if rec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, vbody1, vct1); rec.Code != http.StatusCreated {
		t.Fatalf("vault upload older failed: %d %s", rec.Code, rec.Body.String())
	}
	time.Sleep(15 * time.Millisecond)
	vct2, vbody2 := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"newer.txt": []byte("2")})
	if rec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, vbody2, vct2); rec.Code != http.StatusCreated {
		t.Fatalf("vault upload newer failed: %d %s", rec.Code, rec.Body.String())
	}
	listRec := apiJSON(handler, http.MethodGet, "/api/v1/vault/items", token, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("vault items failed: %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []apiVaultItem `json:"items"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 2 || listResp.Items[0].Filename != "newer.txt" || listResp.Items[1].Filename != "older.txt" {
		t.Fatalf("expected newest-first order [newer.txt older.txt], got %+v", listResp.Items)
	}

	// Enforce MinFreeBytes -> 507 Insufficient Storage on local and vault uploads.
	server.cfg.Limits.MinFreeBytes = 100 << 30
	server.freeBytes = func(string) (uint64, error) { return 1 << 20, nil }

	lct, lbody := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"nope.jpg": jpegBytes})
	if rec := apiRequest(handler, http.MethodPost, "/api/v1/albums/"+localAlbum.ID+"/upload", token, lbody, lct); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected 507 for local upload under MinFreeBytes, got %d: %s", rec.Code, rec.Body.String())
	}
	vct3, vbody3 := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"nope.txt": []byte("x")})
	if rec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, vbody3, vct3); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected 507 for vault upload under MinFreeBytes, got %d: %s", rec.Code, rec.Body.String())
	}
	sct, sbody := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"nope.txt": []byte("x")})
	if rec := apiRequest(handler, http.MethodPost, "/api/v1/vault/seal", token, sbody, sct); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected 507 for vault seal under MinFreeBytes, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reset freeBytes and verify vault.ErrLocked during API upload returns 409 Conflict.
	server.cfg.Limits.MinFreeBytes = 0
	sess, _, _, ok := server.vaultSessions.get(token, server.vaultAutoLock(server.vaultConfig()))
	if !ok {
		t.Fatal("expected active vault session")
	}
	sess.Lock()
	vct4, vbody4 := makeMultipartWithAlbum(t, "", "", "", map[string][]byte{"late.txt": []byte("late")})
	lateRec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, vbody4, vct4)
	if lateRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when vault session locks during API upload, got %d: %s", lateRec.Code, lateRec.Body.String())
	}
}

func TestAPIReviewEndpoints(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	now := time.Now().UTC()

	// Unauthenticated requests return JSON 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/review"},
		{http.MethodPost, "/api/v1/review/resolve"},
		{http.MethodPost, "/api/v1/review/copies"},
		{http.MethodPost, "/api/v1/review/link"},
	} {
		rec := apiJSON(handler, tc.method, tc.path, "", nil)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s unauth returned %d (%s), want JSON 401", tc.method, tc.path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	loginRec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp.Token

	// Empty queue must serialize empty slices as [] rather than null.
	emptyRec := apiJSON(handler, http.MethodGet, "/api/v1/review", token, nil)
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("empty GET /api/v1/review returned %d: %s", emptyRec.Code, emptyRec.Body.String())
	}
	rawEmpty := emptyRec.Body.String()
	for _, want := range []string{`"new":[]`, `"gone":[]`, `"items":[]`, `"waiting_count":0`} {
		if !strings.Contains(rawEmpty, want) {
			t.Errorf("empty review JSON missing %s: %s", want, rawEmpty)
		}
	}

	// Seed new items in a picked album, a gone item in an all album, and a non-review item.
	seedAlbums(t, server, store.Album{ID: "lake", Title: "Lake weekend", ItemCount: 3})
	if err := server.store.SetAlbumSyncMode("lake", store.SyncPicked); err != nil {
		t.Fatalf("set lake sync mode: %v", err)
	}
	seedPickedItem(t, server, "lake", "new-1", now)
	seedPickedItem(t, server, "lake", "new-2", now)
	seedPickedItem(t, server, "lake", "unreviewed", now)
	flagNewForReview(t, server, "new-1")
	flagNewForReview(t, server, "new-2")

	seedAlbums(t, server, store.Album{ID: "iceland", Title: "Iceland 2024", ItemCount: 1})
	if err := server.store.SetAlbumSyncMode("iceland", store.SyncAll); err != nil {
		t.Fatalf("set iceland sync mode: %v", err)
	}
	seedMissingItem(t, server, "iceland", "gone-1", now)

	// Seed two written-off twins sharing one kept copy to verify deduplication in copies.items.
	seedAlbums(t, server, store.Album{ID: "beach", Title: "Beach", ItemCount: 3})
	pool := t.TempDir()
	const fileBody = "the photo of the beach"
	digest := sha256.Sum256([]byte(fileBody))
	for _, key := range []string{"kept", "twin-1", "twin-2"} {
		path := filepath.Join(pool, key+".jpg")
		if err := os.WriteFile(path, []byte(fileBody), 0o600); err != nil {
			t.Fatal(err)
		}
		seedPickedItem(t, server, "beach", key, now)
		item := store.MediaItem{
			MediaKey:  key,
			Filename:  "IMG_1000.jpg",
			LocalPath: path,
			SizeBytes: int64(len(fileBody)),
			SHA256:    hex.EncodeToString(digest[:]),
		}
		if err := server.store.MarkDownloaded(item, now); err != nil {
			t.Fatalf("marking %s downloaded: %v", key, err)
		}
	}
	if err := server.store.MarkMissingUpstream("twin-1", now); err != nil {
		t.Fatalf("marking twin-1 missing: %v", err)
	}
	if err := server.store.MarkMissingUpstream("twin-2", now); err != nil {
		t.Fatalf("marking twin-2 missing: %v", err)
	}

	runs := runsOf(server)
	runs.copies = syncer.Linking{Photos: 3, Separate: 4, Held: 12_000_000}
	runs.activity = "sync"

	// GET /api/v1/review returns all four sections cleanly.
	getRec := apiJSON(handler, http.MethodGet, "/api/v1/review", token, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/review returned %d: %s", getRec.Code, getRec.Body.String())
	}
	var review apiReviewResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &review); err != nil {
		t.Fatalf("unmarshal review response: %v", err)
	}
	if review.WaitingCount != 3 {
		t.Errorf("waiting_count = %d, want 3 (new-1, new-2, gone-1)", review.WaitingCount)
	}
	if len(review.New) != 1 || review.New[0].AlbumID != "lake" || review.New[0].Title != "Lake weekend" || len(review.New[0].Items) != 2 {
		t.Fatalf("unexpected new groups: %+v", review.New)
	}
	if len(review.Gone) != 1 || review.Gone[0].AlbumID != "iceland" || review.Gone[0].Title != "Iceland 2024" || len(review.Gone[0].Items) != 1 {
		t.Fatalf("unexpected gone groups: %+v", review.Gone)
	}
	if review.Copies.Count != 2 || review.Copies.Bytes != int64(2*len(fileBody)) || len(review.Copies.Items) != 1 || review.Copies.Items[0].MediaKey != "kept" {
		t.Fatalf("unexpected copies: %+v", review.Copies)
	}
	if review.Linking.Photos != 3 || review.Linking.Separate != 4 || review.Linking.Bytes != 12_000_000 || review.Linking.SizeLabel != "12.0 MB" || review.Linking.Activity != "sync" {
		t.Fatalf("unexpected linking: %+v", review.Linking)
	}

	// Reject invalid decision, empty media_keys, and oversized media_keys.
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "delete",
		"media_keys": []string{"new-1"},
	}); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid decision returned %d, want 400", rec.Code)
	}
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "approve",
		"media_keys": []string{},
	}); rec.Code != http.StatusBadRequest {
		t.Errorf("empty media_keys returned %d, want 400", rec.Code)
	}
	tooMany := make([]string, maxKeysPerRequest+1)
	for i := range tooMany {
		tooMany[i] = "k"
	}
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "approve",
		"media_keys": tooMany,
	}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized media_keys returned %d, want 413", rec.Code)
	}

	// Approve new-1 plus a non-review key: only new-1 is selected and settled.
	appRec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "approve",
		"media_keys": []string{"new-1", "unreviewed"},
	})
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve returned %d: %s", appRec.Code, appRec.Body.String())
	}
	var resolveResp struct {
		Settled int    `json:"settled"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &resolveResp)
	if resolveResp.Settled != 1 || resolveResp.Message != "1 item will be backed up on the next run." {
		t.Errorf("unexpected approve response: %+v", resolveResp)
	}
	selected, err := server.store.SelectionIn("lake")
	if err != nil {
		t.Fatalf("SelectionIn lake: %v", err)
	}
	if !selected["new-1"] || selected["unreviewed"] {
		t.Errorf("unexpected selection after approve: %+v", selected)
	}

	// Dismiss new-2 clears flag without selecting it.
	disRec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "dismiss",
		"media_keys": []string{"new-2"},
	})
	if disRec.Code != http.StatusOK {
		t.Fatalf("dismiss returned %d: %s", disRec.Code, disRec.Body.String())
	}
	_ = json.Unmarshal(disRec.Body.Bytes(), &resolveResp)
	if resolveResp.Settled != 1 || resolveResp.Message != "1 item left out of the backup." {
		t.Errorf("unexpected dismiss response: %+v", resolveResp)
	}
	selected, _ = server.store.SelectionIn("lake")
	if selected["new-2"] {
		t.Error("dismiss selected new-2")
	}

	// Acknowledge gone-1 clears flag while keeping missing_upstream state.
	ackRec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "acknowledge",
		"media_keys": []string{"gone-1"},
	})
	if ackRec.Code != http.StatusOK {
		t.Fatalf("acknowledge returned %d: %s", ackRec.Code, ackRec.Body.String())
	}
	_ = json.Unmarshal(ackRec.Body.Bytes(), &resolveResp)
	if resolveResp.Settled != 1 || resolveResp.Message != "1 item acknowledged; the files on disk are untouched." {
		t.Errorf("unexpected acknowledge response: %+v", resolveResp)
	}
	goneItem, err := server.store.Item("gone-1")
	if err != nil {
		t.Fatalf("Item gone-1: %v", err)
	}
	if goneItem.State != store.StateMissingUpstream || goneItem.NeedsReview {
		t.Errorf("unexpected gone-1 state after acknowledge: state=%s needs_review=%v", goneItem.State, goneItem.NeedsReview)
	}

	// Re-resolving already settled key returns settled=0.
	againRec := apiJSON(handler, http.MethodPost, "/api/v1/review/resolve", token, map[string]any{
		"decision":   "dismiss",
		"media_keys": []string{"new-2"},
	})
	if againRec.Code != http.StatusOK {
		t.Fatalf("re-resolve returned %d: %s", againRec.Code, againRec.Body.String())
	}
	_ = json.Unmarshal(againRec.Body.Bytes(), &resolveResp)
	if resolveResp.Settled != 0 {
		t.Errorf("expected settled=0 for already settled item, got %+v", resolveResp)
	}

	// POST /api/v1/review/copies removes written-off twins and keeps the verified copy.
	copiesRec := apiJSON(handler, http.MethodPost, "/api/v1/review/copies", token, nil)
	if copiesRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/review/copies returned %d: %s", copiesRec.Code, copiesRec.Body.String())
	}
	var copiesResp struct {
		Removed    int    `json:"removed"`
		Kept       int    `json:"kept"`
		BytesFreed int64  `json:"bytes_freed"`
		Message    string `json:"message"`
	}
	_ = json.Unmarshal(copiesRec.Body.Bytes(), &copiesResp)
	if copiesResp.Removed != 2 || copiesResp.Kept != 0 || copiesResp.BytesFreed != int64(2*len(fileBody)) || !strings.Contains(copiesResp.Message, "2 written-off files removed") {
		t.Errorf("unexpected copies response: %+v", copiesResp)
	}
	for _, gone := range []string{"twin-1.jpg", "twin-2.jpg"} {
		if _, err := os.Stat(filepath.Join(pool, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be removed, stat err=%v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(pool, "kept.jpg")); err != nil {
		t.Errorf("kept.jpg should stay on disk: %v", err)
	}

	// POST /api/v1/review/link: idle -> 202, busy -> 409.
	runs.activity = ""
	linkRec := apiJSON(handler, http.MethodPost, "/api/v1/review/link", token, nil)
	if linkRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/v1/review/link idle returned %d: %s", linkRec.Code, linkRec.Body.String())
	}
	var linkResp struct {
		Started bool   `json:"started"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(linkRec.Body.Bytes(), &linkResp)
	if !linkResp.Started || linkResp.Message != "Linking the copies has started." {
		t.Errorf("unexpected link response: %+v", linkResp)
	}
	if calls := runs.calls(); len(calls) != 1 || calls[0] != "link:mobile app" {
		t.Errorf("expected runner call [link:mobile app], got %v", calls)
	}

	runs.err = syncer.ErrRunInProgress
	busyRec := apiJSON(handler, http.MethodPost, "/api/v1/review/link", token, nil)
	if busyRec.Code != http.StatusConflict {
		t.Fatalf("POST /api/v1/review/link busy returned %d: %s", busyRec.Code, busyRec.Body.String())
	}
	if !strings.Contains(busyRec.Body.String(), `"a run is already in progress"`) {
		t.Errorf("unexpected busy error body: %s", busyRec.Body.String())
	}
}

func TestAPIVaultDirectoryUploadAndSeal(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()

	loginRec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp.Token

	initRec := apiJSON(handler, http.MethodPost, "/api/v1/vault/init", token, map[string]string{
		"passphrase": testVaultPass,
		"confirm":    testVaultPass,
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("vault init failed: %d %s", initRec.Code, initRec.Body.String())
	}

	ct, body := makeMultipartWithRelPaths(t, "", "notes", "tag1", []uploadTestPart{
		{relPath: "Summer/Beach/a.txt", filename: "a.txt", body: []byte("alpha")},
		{relPath: "Summer/Beach/.DS_Store", filename: ".DS_Store", body: []byte("junk")},
		{relPath: "Summer/City/b.txt", filename: "b.txt", body: []byte("beta")},
	})
	upRec := apiRequest(handler, http.MethodPost, "/api/v1/vault/upload", token, body, ct)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("api vault upload failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		Items []apiVaultItem `json:"items"`
	}
	if err := json.Unmarshal(upRec.Body.Bytes(), &upResp); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if len(upResp.Items) != 2 || upResp.Items[0].Filename != "a.txt" || upResp.Items[1].Filename != "b.txt" {
		t.Fatalf("expected items [a.txt b.txt] in sealed order, got %+v", upResp.Items)
	}
	if len(upResp.Items[0].AlbumIDs) != 1 || len(upResp.Items[1].AlbumIDs) != 1 || upResp.Items[0].AlbumIDs[0] == upResp.Items[1].AlbumIDs[0] {
		t.Fatalf("expected distinct auto-created album IDs, got %+v", upResp.Items)
	}

	// Lock and seal via API with relative_path, then unlock and verify albums.
	if rec := apiJSON(handler, http.MethodPost, "/api/v1/vault/lock", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("api vault lock failed: %d", rec.Code)
	}
	sct, sbody := makeMultipartWithRelPaths(t, "", "", "", []uploadTestPart{
		{relPath: "Autumn/Hike/c.txt", filename: "c.txt", body: []byte("gamma")},
		{relPath: "Autumn/__MACOSX/._c.txt", filename: "._c.txt", body: []byte("junk")},
	})
	sealRec := apiRequest(handler, http.MethodPost, "/api/v1/vault/seal", token, sbody, sct)
	if sealRec.Code != http.StatusCreated {
		t.Fatalf("api vault seal failed: %d %s", sealRec.Code, sealRec.Body.String())
	}
	var sealResp struct {
		Sealed []map[string]any `json:"sealed"`
	}
	_ = json.Unmarshal(sealRec.Body.Bytes(), &sealResp)
	if len(sealResp.Sealed) != 1 {
		t.Fatalf("expected 1 sealed item (junk filtered), got %+v", sealResp.Sealed)
	}

	if rec := apiJSON(handler, http.MethodPost, "/api/v1/vault/unlock", token, map[string]string{"passphrase": testVaultPass}); rec.Code != http.StatusOK {
		t.Fatalf("api vault unlock failed: %d %s", rec.Code, rec.Body.String())
	}
	listRec := apiJSON(handler, http.MethodGet, "/api/v1/vault/items", token, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("api vault items failed: %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items  []apiVaultItem  `json:"items"`
		Albums []apiVaultAlbum `json:"albums"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	albumByName := make(map[string]apiVaultAlbum, len(listResp.Albums))
	for _, a := range listResp.Albums {
		albumByName[a.Name] = a
	}
	for _, want := range []string{"Summer / Beach", "Summer / City", "Autumn / Hike"} {
		if _, ok := albumByName[want]; !ok {
			t.Errorf("expected album %q, got %+v", want, listResp.Albums)
		}
	}
	for _, item := range listResp.Items {
		if item.Filename == "c.txt" {
			wantID := albumByName["Autumn / Hike"].ID
			if len(item.AlbumIDs) != 1 || item.AlbumIDs[0] != wantID {
				t.Errorf("c.txt AlbumIDs = %v, want [%s]", item.AlbumIDs, wantID)
			}
		}
	}
}

func TestAPIVideoCooldown(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()

	// Unauthenticated resume returns JSON 401.
	unauth := apiJSON(handler, http.MethodPost, "/api/v1/videos/resume", "", nil)
	if unauth.Code != http.StatusUnauthorized || !strings.Contains(unauth.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 401, got %d (%s): %s", unauth.Code, unauth.Header().Get("Content-Type"), unauth.Body.String())
	}

	loginRec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp.Token

	type statusCooldown struct {
		VideoCooldown struct {
			Active bool   `json:"active"`
			Until  string `json:"until"`
			Reason string `json:"reason"`
		} `json:"video_cooldown"`
	}

	// No cooldown set -> active is false.
	stRec := apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status failed: %d %s", stRec.Code, stRec.Body.String())
	}
	var st statusCooldown
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st.VideoCooldown.Active || st.VideoCooldown.Until != "" || st.VideoCooldown.Reason != "" {
		t.Fatalf("expected inactive empty video_cooldown initially, got %+v", st.VideoCooldown)
	}

	// An expired cooldown in SQLite is reported as inactive with empty until/reason.
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if err := server.store.SetVideoCooldown(past, "stale restriction", past.Add(-24*time.Hour)); err != nil {
		t.Fatalf("SetVideoCooldown(past): %v", err)
	}
	stRec = apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status with expired cooldown failed: %d %s", stRec.Code, stRec.Body.String())
	}
	st = statusCooldown{}
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status with expired cooldown: %v", err)
	}
	if st.VideoCooldown.Active || st.VideoCooldown.Until != "" || st.VideoCooldown.Reason != "" {
		t.Fatalf("expected inactive empty video_cooldown when expired, got %+v", st.VideoCooldown)
	}

	// Set an active cooldown and verify status reports active, RFC3339 until, and reason.
	now := time.Now().UTC().Truncate(time.Second)
	until := now.Add(6 * time.Hour)
	const reason = "HTTP 403 restriction from Google"
	if err := server.store.SetVideoCooldown(until, reason, now); err != nil {
		t.Fatalf("SetVideoCooldown: %v", err)
	}
	stRec = apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status with cooldown failed: %d %s", stRec.Code, stRec.Body.String())
	}
	st = statusCooldown{}
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status with cooldown: %v", err)
	}
	wantUntil := until.UTC().Format(time.RFC3339)
	if !st.VideoCooldown.Active || st.VideoCooldown.Until != wantUntil || st.VideoCooldown.Reason != reason {
		t.Fatalf("unexpected video_cooldown: got %+v, want active=true until=%q reason=%q", st.VideoCooldown, wantUntil, reason)
	}

	// Authenticated resume clears cooldown and returns {"ok": true}.
	resRec := apiJSON(handler, http.MethodPost, "/api/v1/videos/resume", token, nil)
	if resRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/videos/resume failed: %d %s", resRec.Code, resRec.Body.String())
	}
	var okResp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(resRec.Body.Bytes(), &okResp); err != nil || !okResp.OK {
		t.Fatalf("unexpected resume response: %s", resRec.Body.String())
	}

	stRec = apiJSON(handler, http.MethodGet, "/api/v1/status", token, nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status after resume failed: %d %s", stRec.Code, stRec.Body.String())
	}
	st = statusCooldown{}
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status after resume: %v", err)
	}
	if st.VideoCooldown.Active {
		t.Fatalf("expected video_cooldown.active=false after resume, got %+v", st.VideoCooldown)
	}
}
