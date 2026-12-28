package web

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"gpb/internal/vault"
)

func clickAndWaitForLoad(t *testing.T, browser context.Context, selector string) {
	t.Helper()
	loaded := make(chan struct{}, 1)
	subCtx, cancel := context.WithCancel(browser)
	defer cancel()
	chromedp.ListenTarget(subCtx, func(ev any) {
		if _, ok := ev.(*page.EventLoadEventFired); ok {
			select {
			case loaded <- struct{}{}:
			default:
			}
		}
	})
	if err := chromedp.Run(browser, chromedp.Click(selector, chromedp.ByQuery)); err != nil {
		t.Fatalf("clicking %s: %v", selector, err)
	}
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for page load after clicking %s", selector)
	}
}

//	GPB_BROWSER=1 go test -v ./internal/web/ -run TestVaultDirectory
func TestVaultDirectoryDropAndSealInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := newVaultTestServer(t)
	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()

	var jsErrors []string
	chromedp.ListenTarget(browser, func(ev any) {
		switch e := ev.(type) {
		case *runtime.EventExceptionThrown:
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})

	logIn(t, browser, site.URL)

	// Initialize the vault through the web UI (lands on unlocked /vault).
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(`#vault-init-passphrase`),
		chromedp.SendKeys(`#vault-init-passphrase`, testVaultPass),
		chromedp.SendKeys(`#vault-init-confirm`, testVaultPass),
		chromedp.Click(`form[action="/vault/init"] button[type="submit"]`),
		chromedp.WaitVisible(`form[action="/vault/upload"] [data-dropzone]`),
	); err != nil {
		t.Fatalf("initializing vault in browser: %v", err)
	}

	// Simulate a recursive folder drop where Day 1 has >100 entries delivered across
	// multiple readEntries batches, plus a .DS_Store file and a __MACOSX directory.
	dropUnlockedJS := `
		(function () {
			function makeFileEntry(name, fullPath, body) {
				return {
					isFile: true,
					isDirectory: false,
					name: name,
					fullPath: fullPath,
					file: function (cb) {
						cb(new File([body], name, { type: "text/plain" }));
					}
				};
			}
			function makeDirEntry(name, children) {
				return {
					isFile: false,
					isDirectory: true,
					name: name,
					createReader: function () {
						let offset = 0;
						return {
							readEntries: function (cb) {
								const batch = children.slice(offset, offset + 45);
								offset += batch.length;
								setTimeout(() => cb(batch), 0);
							}
						};
					}
				};
			}
			const many = [];
			for (let i = 0; i < 105; i++) {
				many.push(makeFileEntry("note-" + i + ".txt", "/Trip/Day 1/note-" + i + ".txt", "body-" + i));
			}
			many.push(makeFileEntry(".DS_Store", "/Trip/Day 1/.DS_Store", "junk"));
			const macosx = makeDirEntry("__MACOSX", [makeFileEntry("._ghost.txt", "/Trip/__MACOSX/._ghost.txt", "junk")]);
			const day1 = makeDirEntry("Day 1", many);
			const broken = {
				isFile: true,
				isDirectory: false,
				name: "unreadable.txt",
				fullPath: "/Trip/Day 2/unreadable.txt",
				file: function (_cb, errCb) {
					errCb(new Error("permission denied"));
				}
			};
			const day2 = makeDirEntry("Day 2", [makeFileEntry("second.txt", "/Trip/Day 2/second.txt", "two"), broken]);
			const root = makeDirEntry("Trip", [day1, day2, macosx]);

			const zone = document.querySelector('form[action="/vault/upload"] [data-dropzone]');
			const ev = new Event("drop", { bubbles: true, cancelable: true });
			Object.defineProperty(ev, "dataTransfer", {
				value: {
					items: [{ kind: "file", webkitGetAsEntry: () => root }],
					files: []
				}
			});
			zone.dispatchEvent(ev);
		})();
	`
	if err := chromedp.Run(browser,
		chromedp.Evaluate(dropUnlockedJS, nil),
		chromedp.Poll(`document.querySelector('form[action="/vault/upload"] [data-dropzone-summary]').textContent.includes("106 files")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("simulating unlocked multi-batch folder drop: %v", err)
	}

	var summary string
	var renderedItems int
	var hasMoreRow bool
	var firstMeta string
	if err := chromedp.Run(browser,
		chromedp.Text(`form[action="/vault/upload"] [data-dropzone-summary]`, &summary),
		chromedp.Evaluate(`document.querySelectorAll('form[action="/vault/upload"] .dropzone-item').length`, &renderedItems),
		chromedp.Evaluate(`Boolean(document.querySelector('form[action="/vault/upload"] .dropzone-item-more'))`, &hasMoreRow),
		chromedp.Text(`form[action="/vault/upload"] .dropzone-item .dropzone-item-info .small`, &firstMeta),
	); err != nil {
		t.Fatalf("reading dropzone preview state: %v", err)
	}
	if !strings.Contains(summary, "106 files") || !strings.Contains(summary, "2 folder albums") {
		t.Errorf("unexpected preview summary: %q", summary)
	}
	if renderedItems != 100 || !hasMoreRow {
		t.Errorf("expected 100 rendered preview items plus more row, got items=%d more=%v", renderedItems, hasMoreRow)
	}
	if !strings.Contains(firstMeta, "Trip / Day 1") {
		t.Errorf("expected first item preview to show album label 'Trip / Day 1', got %q", firstMeta)
	}

	// Submit the unlocked folder upload and wait for redirect back to /vault with created albums.
	clickAndWaitForLoad(t, browser, `form[action="/vault/upload"] button[type="submit"]`)
	var afterUploadText string
	if err := chromedp.Run(browser, chromedp.Text(`body`, &afterUploadText)); err != nil {
		t.Fatalf("reading vault page after folder upload: %v", err)
	}
	for _, want := range []string{"106 files", "2 folder albums", "Trip / Day 1", "Trip / Day 2", "note-104.txt", "second.txt"} {
		if !strings.Contains(afterUploadText, want) {
			t.Errorf("expected %q on /vault after upload", want)
		}
	}

	// Lock the vault and simulate a folder drop into the locked seal dropzone.
	dropSealJS := `
		(function () {
			function makeFileEntry(name, fullPath, body) {
				return {
					isFile: true,
					isDirectory: false,
					name: name,
					fullPath: fullPath,
					file: function (cb) {
						cb(new File([body], name, { type: "text/plain" }));
					}
				};
			}
			function makeDirEntry(name, children) {
				return {
					isFile: false,
					isDirectory: true,
					name: name,
					createReader: function () {
						let done = false;
						return {
							readEntries: function (cb) {
								if (done) { cb([]); return; }
								done = true;
								cb(children);
							}
						};
					}
				};
			}
			const root = makeDirEntry("LockedDir", [
				makeFileEntry("sealed.txt", "/LockedDir/sealed.txt", "secret"),
				makeFileEntry("Thumbs.db", "/LockedDir/Thumbs.db", "junk")
			]);
			const zone = document.querySelector('form[action="/vault/seal"] [data-dropzone]');
			const ev = new Event("drop", { bubbles: true, cancelable: true });
			Object.defineProperty(ev, "dataTransfer", {
				value: {
					items: [{ kind: "file", webkitGetAsEntry: () => root }],
					files: []
				}
			});
			zone.dispatchEvent(ev);
		})();
	`
	clickAndWaitForLoad(t, browser, `form[action="/vault/lock"] button[type="submit"]`)
	if err := chromedp.Run(browser,
		chromedp.WaitVisible(`form[action="/vault/seal"] [data-dropzone]`),
		chromedp.Evaluate(dropSealJS, nil),
		chromedp.Poll(`document.querySelector('form[action="/vault/seal"] [data-dropzone-summary]').textContent.includes("LockedDir")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("simulating locked seal folder drop: %v", err)
	}

	var sealSummary string
	if err := chromedp.Run(browser,
		chromedp.Text(`form[action="/vault/seal"] [data-dropzone-summary]`, &sealSummary),
	); err != nil {
		t.Fatalf("reading seal dropzone summary: %v", err)
	}
	if !strings.Contains(sealSummary, "1 file") || !strings.Contains(sealSummary, "on unlock") {
		t.Errorf("unexpected seal summary: %q", sealSummary)
	}

	clickAndWaitForLoad(t, browser, `form[action="/vault/seal"] button[type="submit"]`)
	var afterSealText string
	var sealLocation string
	if err := chromedp.Run(browser,
		chromedp.Text(`body`, &afterSealText),
		chromedp.Location(&sealLocation),
		chromedp.SendKeys(`#vault-unlock-passphrase`, testVaultPass),
	); err != nil {
		t.Fatalf("reading vault page after seal: %v", err)
	}
	if !strings.Contains(afterSealText, "Sealed 1 file into the inbox") || !strings.Contains(afterSealText, "1 folder album") {
		t.Errorf("unexpected seal notice on /vault: %q", afterSealText)
	}
	if strings.Contains(sealLocation, "LockedDir") {
		t.Errorf("vault seal redirect URL leaked album name: %q", sealLocation)
	}

	clickAndWaitForLoad(t, browser, `form[action="/vault/unlock"] button[type="submit"]`)
	var bodyText string
	if err := chromedp.Run(browser, chromedp.Text(`body`, &bodyText)); err != nil {
		t.Fatalf("reading final vault body: %v", err)
	}
	for _, want := range []string{"107 items", "LockedDir", "sealed.txt"} {
		if !strings.Contains(bodyText, want) {
			t.Errorf("expected %q on /vault after unlocking sealed folder", want)
		}
	}
	for _, junk := range []string{".DS_Store", "._ghost.txt", "Thumbs.db", "__MACOSX"} {
		if strings.Contains(bodyText, junk) {
			t.Errorf("unexpected junk name %q visible on /vault", junk)
		}
	}
	if len(jsErrors) > 0 {
		t.Fatalf("browser reported JavaScript errors: %v", fmt.Sprint(jsErrors))
	}
}

func TestVaultAlbumViewNavigationInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := newVaultTestServer(t)
	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()

	var jsErrors []string
	chromedp.ListenTarget(browser, func(ev any) {
		switch e := ev.(type) {
		case *runtime.EventExceptionThrown:
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})

	logIn(t, browser, site.URL)

	// Initialize the vault and create an album with one photo.
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(`#vault-init-passphrase`),
		chromedp.SendKeys(`#vault-init-passphrase`, testVaultPass),
		chromedp.SendKeys(`#vault-init-confirm`, testVaultPass),
		chromedp.Click(`form[action="/vault/init"] button[type="submit"]`),
		chromedp.WaitVisible(`#vault-new-album-name`),
		chromedp.SendKeys(`#vault-new-album-name`, "Roadtrip"),
	); err != nil {
		t.Fatalf("initializing vault in browser: %v", err)
	}
	clickAndWaitForLoad(t, browser, `form[action="/vault/albums"] button[type="submit"]`)

	// Wait for the album card to appear and click it to open the dedicated album view.
	var hasAlbumsGrid bool
	var heading string
	var bodyText string
	var albumLocation string
	if err := chromedp.Run(browser,
		chromedp.WaitVisible(`.vault-albums-grid .vault-album-link`),
	); err != nil {
		t.Fatalf("waiting for album card: %v", err)
	}
	clickAndWaitForLoad(t, browser, `.vault-albums-grid .vault-album-link`)
	if err := chromedp.Run(browser,
		chromedp.Text(`h1`, &heading),
		chromedp.Text(`body`, &bodyText),
		chromedp.Location(&albumLocation),
		chromedp.Evaluate(`Boolean(document.querySelector('.vault-albums-grid'))`, &hasAlbumsGrid),
	); err != nil {
		t.Fatalf("inspecting dedicated album view: %v", err)
	}
	if heading != "Roadtrip" {
		t.Errorf("album view h1 = %q, want %q", heading, "Roadtrip")
	}
	if hasAlbumsGrid {
		t.Errorf("expected .vault-albums-grid to be absent in dedicated album view")
	}
	if !strings.Contains(bodyText, "← Back to vault") {
		t.Errorf("expected back link in dedicated album view")
	}
	parsedAlbumURL, err := url.Parse(albumLocation)
	if err != nil || parsedAlbumURL.Query().Get("album") == "" {
		t.Fatalf("expected /vault?album=<id> URL, got %q (err=%v)", albumLocation, err)
	}
	albumID := parsedAlbumURL.Query().Get("album")

	// Upload beach.jpg through the album's dropzone and confirm it stays in the album
	// with #vault-grid rendered above the upload form.
	beachPath := filepath.Join(t.TempDir(), "beach.jpg")
	if err := os.WriteFile(beachPath, makeTestJPEG(t, 1600, 1200), 0o600); err != nil {
		t.Fatalf("writing beach.jpg: %v", err)
	}
	if err := chromedp.Run(browser,
		chromedp.WaitVisible(`#vault-upload-files`),
		chromedp.SetUploadFiles(`#vault-upload-files`, []string{beachPath}),
		chromedp.Poll(`document.querySelector('form[action^="/vault/upload"] [data-dropzone-summary]').textContent.includes("1 file")`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("staging beach.jpg in album dropzone: %v", err)
	}
	clickAndWaitForLoad(t, browser, `form[action^="/vault/upload"] button[type="submit"]`)

	var afterUploadLoc string
	var gridAboveUpload bool
	if err := chromedp.Run(browser,
		chromedp.Location(&afterUploadLoc),
		chromedp.WaitVisible(`#vault-grid .vault-cell`),
		chromedp.Text(`h1`, &heading),
		chromedp.Evaluate(`(function () {
			const grid = document.getElementById("vault-grid");
			const form = document.querySelector('form[action^="/vault/upload"]');
			if (!grid || !form) return false;
			return grid.getBoundingClientRect().top < form.getBoundingClientRect().top;
		})()`, &gridAboveUpload),
	); err != nil {
		t.Fatalf("inspecting album view after photo upload: %v", err)
	}
	if parsed, err := url.Parse(afterUploadLoc); err != nil || parsed.Query().Get("album") != albumID {
		t.Errorf("upload redirect URL = %q, want album=%s", afterUploadLoc, albumID)
	}
	if heading != "Roadtrip" {
		t.Errorf("after upload h1 = %q, want %q", heading, "Roadtrip")
	}
	if !gridAboveUpload {
		t.Errorf("expected #vault-grid to appear visually above the upload form")
	}

	// Clicking the photo opens the lightbox viewer; clicking, wheeling, dragging, and
	// keyboard zoom all work, and closing returns to the album view.
	measureVaultImg := `(function () {
		const img = document.querySelector('dialog.vault-viewer img');
		const stage = document.querySelector('dialog.vault-viewer .vault-viewer-stage');
		if (!img || !stage) return null;
		const r = img.getBoundingClientRect();
		const s = stage.getBoundingClientRect();
		return { x: r.left, y: r.top, w: r.width, h: r.height, sx: s.left, sy: s.top, sw: s.width, sh: s.height, near: stage.classList.contains('vault-viewer-near') };
	})()`
	type vaultImgBox struct {
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
		W    float64 `json:"w"`
		H    float64 `json:"h"`
		SX   float64 `json:"sx"`
		SY   float64 `json:"sy"`
		SW   float64 `json:"sw"`
		SH   float64 `json:"sh"`
		Near bool    `json:"near"`
	}
	var opened, clicked, back, wheeled, panned, keyZoom, resetBox vaultImgBox
	var viewerClosed bool
	if err := chromedp.Run(browser,
		chromedp.Click(`#vault-grid .vault-cell [data-vault-open]`, chromedp.ByQuery),
		chromedp.WaitVisible(`dialog.vault-viewer[open]`),
		chromedp.Poll(`(function(){ const img = document.querySelector('dialog.vault-viewer img'); return Boolean(img && img.complete && img.naturalWidth > 0); })()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(measureVaultImg, &opened),
		chromedp.Click(`dialog.vault-viewer img`, chromedp.ByQuery),
		chromedp.Evaluate(measureVaultImg, &clicked),
		chromedp.Click(`dialog.vault-viewer img`, chromedp.ByQuery),
		chromedp.Evaluate(measureVaultImg, &back),
	); err != nil {
		t.Fatalf("testing vault viewer click-to-zoom in album view: %v", err)
	}
	if clicked.W <= opened.W || !clicked.Near {
		t.Errorf("click on vault image did not zoom in: opened=%.1f clicked=%.1f near=%v", opened.W, clicked.W, clicked.Near)
	}
	if back.W > opened.W+1 || back.Near {
		t.Errorf("second click on vault image did not zoom out: opened=%.1f back=%.1f near=%v", opened.W, back.W, back.Near)
	}

	px, py := back.X+back.W/4, back.Y+back.H/4
	if err := chromedp.Run(browser,
		turnTheWheel(px, py, -320),
		chromedp.Evaluate(measureVaultImg, &wheeled),
	); err != nil {
		t.Fatalf("wheeling over vault viewer image: %v", err)
	}
	if wheeled.W <= back.W || !wheeled.Near {
		t.Errorf("wheel over vault image did not zoom in: before=%.1f after=%.1f near=%v", back.W, wheeled.W, wheeled.Near)
	}

	cx, cy := wheeled.SX+wheeled.SW/2, wheeled.SY+wheeled.SH/2
	if err := chromedp.Run(browser,
		dragThePhotograph(cx, cy, cx-120, cy),
		chromedp.Evaluate(measureVaultImg, &panned),
		chromedp.KeyEvent("0"),
		chromedp.Evaluate(measureVaultImg, &resetBox),
		chromedp.KeyEvent("+"),
		chromedp.Evaluate(measureVaultImg, &keyZoom),
		chromedp.Click(`dialog.vault-viewer [data-close]`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('dialog.vault-viewer[open]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`!document.querySelector('dialog.vault-viewer[open]')`, &viewerClosed),
		chromedp.Text(`h1`, &heading),
	); err != nil {
		t.Fatalf("testing vault viewer pan/keyboard zoom/close: %v", err)
	}
	if panned.X >= wheeled.X-10 || panned.W < wheeled.W-1 {
		t.Errorf("dragging zoomed vault image did not pan cleanly: before=(x=%.1f,w=%.1f) after=(x=%.1f,w=%.1f)", wheeled.X, wheeled.W, panned.X, panned.W)
	}
	if resetBox.W > opened.W+1 || resetBox.Near {
		t.Errorf("pressing 0 did not reset vault image zoom: opened=%.1f reset=%.1f near=%v", opened.W, resetBox.W, resetBox.Near)
	}
	if keyZoom.W <= opened.W || !keyZoom.Near {
		t.Errorf("pressing + did not zoom vault image: opened=%.1f keyZoom=%.1f near=%v", opened.W, keyZoom.W, keyZoom.Near)
	}
	if !viewerClosed {
		t.Errorf("expected vault viewer to close cleanly")
	}
	if heading != "Roadtrip" {
		t.Errorf("after closing viewer h1 = %q, want %q", heading, "Roadtrip")
	}

	// Click "← Back to vault" to return to the root vault view.
	clickAndWaitForLoad(t, browser, `.crumbs a[href="/vault"]`)
	if err := chromedp.Run(browser,
		chromedp.Text(`h1`, &heading),
		chromedp.Evaluate(`Boolean(document.querySelector('.vault-albums-grid'))`, &hasAlbumsGrid),
	); err != nil {
		t.Fatalf("inspecting vault root after navigating back: %v", err)
	}
	if heading != "Vault" {
		t.Errorf("root vault h1 = %q, want %q", heading, "Vault")
	}
	if !hasAlbumsGrid {
		t.Errorf("expected .vault-albums-grid to be visible on vault root")
	}
	if len(jsErrors) > 0 {
		t.Fatalf("browser reported JavaScript errors: %v", fmt.Sprint(jsErrors))
	}
}

func TestVaultVirtualizedGridInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := newVaultTestServer(t)
	var thumbRequests atomic.Int64
	baseHandler := server.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/vault/thumb/") {
			thumbRequests.Add(1)
		}
		baseHandler.ServeHTTP(w, r)
	})
	site := httptest.NewServer(wrapped)
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()

	var jsErrors []string
	chromedp.ListenTarget(browser, func(ev any) {
		switch e := ev.(type) {
		case *runtime.EventExceptionThrown:
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})

	logIn(t, browser, site.URL)

	// Initialize vault via web UI so the browser's web session holds the unlocked handle.
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(`#vault-init-passphrase`),
		chromedp.SendKeys(`#vault-init-passphrase`, testVaultPass),
		chromedp.SendKeys(`#vault-init-confirm`, testVaultPass),
		chromedp.Click(`form[action="/vault/init"] button[type="submit"]`),
		chromedp.WaitVisible(`#vault-lock-button, form[action="/vault/lock"] button[type="submit"]`),
	); err != nil {
		t.Fatalf("initializing vault in browser: %v", err)
	}

	// Grab the unlocked session directly from server.vaultSessions to seed 260 photos quickly.
	server.vaultSessions.mu.Lock()
	var sess *vault.Session
	for _, entry := range server.vaultSessions.entries {
		sess = entry.session
		break
	}
	server.vaultSessions.mu.Unlock()
	if sess == nil {
		t.Fatal("expected unlocked vault session after browser init")
	}

	var albums []vault.VaultAlbum
	for i := range 3 {
		a, err := sess.CreateAlbum(fmt.Sprintf("Set %d", i))
		if err != nil {
			t.Fatalf("creating album %d: %v", i, err)
		}
		albums = append(albums, a)
	}

	ctx := context.Background()
	jpegBytes := makeTestJPEG(t, 24, 24)
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for i := range 260 {
		captured := base.Add(-time.Duration(i) * time.Hour)
		if i >= 130 {
			captured = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC).Add(-time.Duration(i-130) * time.Hour)
		}
		meta := vault.BlobMeta{
			Filename:   fmt.Sprintf("img-%03d.jpg", i),
			MIME:       "image/jpeg",
			Kind:       vault.KindPhoto,
			CapturedAt: captured,
			AddedAt:    captured,
			AlbumIDs:   []string{albums[i%len(albums)].ID},
			Notes:      fmt.Sprintf("initial-note-%03d", i),
		}
		if _, err := sess.Seal(ctx, bytes.NewReader(jpegBytes), meta, jpegBytes); err != nil {
			t.Fatalf("seeding photo %d: %v", i, err)
		}
	}
	if _, _, err := sess.SyncInbox(); err != nil {
		t.Fatalf("syncing seeded inbox batch: %v", err)
	}

	thumbRequests.Store(0)
	var timelineActive bool
	var pagerRemoved bool
	var mountedCount int
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitReady(`#vault-grid`),
		chromedp.Poll(`document.querySelector('#vault-grid').classList.contains('timeline')`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate(`document.getElementById('vault-grid').scrollIntoView({ behavior: 'instant', block: 'start' })`, nil),
		chromedp.WaitVisible(`#vault-grid.timeline .vault-cell`),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate(`Boolean(document.querySelector('#vault-grid.timeline'))`, &timelineActive),
		chromedp.Evaluate(`!document.querySelector('nav.pager[data-vault-media-pager]')`, &pagerRemoved),
		chromedp.Evaluate(`document.querySelectorAll('#vault-grid .vault-cell').length`, &mountedCount),
	); err != nil {
		t.Fatalf("loading virtualized /vault: %v (jsErrors=%v)", err, jsErrors)
	}
	initialThumbs := thumbRequests.Load()
	if !timelineActive {
		t.Errorf("expected #vault-grid.timeline to be active")
	}
	if !pagerRemoved {
		t.Errorf("expected nav.pager[data-vault-media-pager] to be removed by virtualization")
	}
	if mountedCount == 0 || mountedCount >= 80 {
		t.Errorf("mounted .vault-cell count = %d, want 1..79", mountedCount)
	}
	if initialThumbs >= 80 {
		t.Errorf("initial /vault/thumb/ requests = %d, want < 80", initialThumbs)
	}

	// Open the first item (index 0) and step backward to verify wrap-around to 260 of 260.
	var wrappedCounter string
	if err := chromedp.Run(browser,
		chromedp.Click(`#vault-grid .vault-cell[data-index="0"] [data-vault-open]`, chromedp.ByQuery),
		chromedp.WaitVisible(`dialog.vault-viewer[open]`),
		chromedp.Click(`dialog.vault-viewer [data-step="-1"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('dialog.vault-viewer .vault-viewer-counter')?.textContent === "260 of 260"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text(`dialog.vault-viewer .vault-viewer-counter`, &wrappedCounter),
		chromedp.Click(`dialog.vault-viewer [data-close]`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('dialog.vault-viewer[open]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("testing lightbox backward wrap-around: %v", err)
	}
	if wrappedCounter != "260 of 260" {
		t.Errorf("wrapped lightbox counter = %q, want %q", wrappedCounter, "260 of 260")
	}

	// Resize the grid container width and confirm relayout clears stale rows cleanly without overlap.
	var relayoutOK bool
	if err := chromedp.Run(browser,
		chromedp.Evaluate(`(function () {
			document.querySelector("main").style.maxWidth = "480px";
		})()`, nil),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`(function () {
			const rows = Array.from(document.querySelectorAll('#vault-grid .timeline-row'));
			if (rows.length === 0) return false;
			const cols = getComputedStyle(rows[0]).gridTemplateColumns.split(" ").filter(Boolean).length;
			for (let i = 0; i < rows.length; i++) {
				const count = rows[i].querySelectorAll('.vault-cell').length;
				if (count > cols) return false;
			}
			const rects = rows.map((r) => r.getBoundingClientRect()).sort((a, b) => a.top - b.top);
			for (let i = 1; i < rects.length; i++) {
				if (rects[i].top < rects[i - 1].bottom - 1) return false;
			}
			return true;
		})()`, &relayoutOK),
		chromedp.Evaluate(`(function () {
			document.querySelector("main").style.maxWidth = "";
		})()`, nil),
		chromedp.Sleep(250*time.Millisecond),
	); err != nil {
		t.Fatalf("testing relayout on resize: %v", err)
	}
	if !relayoutOK {
		t.Errorf("relayout on resize left stale row cell counts or overlapping rows")
	}

	// Scroll to the bottom of #vault-grid and wait until a cell from window 2 (index >= 200) is mounted.
	if err := chromedp.Run(browser,
		chromedp.Evaluate(`(function () {
			const grid = document.getElementById("vault-grid");
			window.scrollTo({ top: grid.getBoundingClientRect().top + window.scrollY + grid.offsetHeight - window.innerHeight, behavior: "instant" });
		})()`, nil),
		chromedp.Poll(`Array.from(document.querySelectorAll('#vault-grid .vault-cell')).some((el) => Number(el.dataset.index) >= 200)`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("scrolling to second window of /vault: %v", err)
	}

	// Click a mounted cell to open the lightbox and verify counter shows "of 260".
	var counterText string
	if err := chromedp.Run(browser,
		chromedp.Click(`#vault-grid .vault-cell[data-id] [data-vault-open]`, chromedp.ByQuery),
		chromedp.WaitVisible(`dialog.vault-viewer[open]`),
		chromedp.Text(`dialog.vault-viewer .vault-viewer-counter`, &counterText),
		chromedp.Click(`dialog.vault-viewer [data-close]`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('dialog.vault-viewer[open]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("opening/closing lightbox on virtualized grid: %v", err)
	}
	if !strings.Contains(counterText, "of 260") {
		t.Errorf("lightbox counter = %q, want substring %q", counterText, "of 260")
	}

	// Click [data-vault-edit] on a mounted cell, verify shared edit dialog populates, edit notes & submit.
	var editedID string
	var origNote string
	if err := chromedp.Run(browser,
		chromedp.Evaluate(`(function () {
			const cell = document.querySelector('#vault-grid .vault-cell[data-id]');
			return cell ? cell.dataset.id : "";
		})()`, &editedID),
		chromedp.Click(`#vault-grid .vault-cell[data-id] [data-vault-edit]`, chromedp.ByQuery),
		chromedp.WaitVisible(`#vault-edit-dialog[open]`),
		chromedp.Value(`#vault-edit-notes`, &origNote),
		chromedp.SetValue(`#vault-edit-notes`, "updated-via-shared-dialog"),
	); err != nil {
		t.Fatalf("opening shared edit dialog: %v", err)
	}
	if editedID == "" || !strings.HasPrefix(origNote, "initial-note-") {
		t.Errorf("shared edit dialog did not populate properly: id=%q notes=%q", editedID, origNote)
	}
	clickAndWaitForLoad(t, browser, `#vault-edit-form button[type="submit"]`)

	updated, err := sess.Get(editedID)
	if err != nil {
		t.Fatalf("reading updated item %s: %v", editedID, err)
	}
	if updated.Notes != "updated-via-shared-dialog" {
		t.Errorf("updated notes = %q, want %q", updated.Notes, "updated-via-shared-dialog")
	}

	if len(jsErrors) > 0 {
		t.Fatalf("browser reported JavaScript errors: %v", fmt.Sprint(jsErrors))
	}
}
