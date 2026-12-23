package web

import (
	"context"
	"io/fs"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"gpb/internal/store"
)

func readWebAsset(t *testing.T, name string) string {
	t.Helper()
	raw, err := fs.ReadFile(assets, name)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(raw)
}

func TestMobileStylesheetGuards(t *testing.T) {
	css := readWebAsset(t, "static/app.css")

	for _, want := range []string{
		"@media (max-width: 52rem)",
		"@media (max-width: 48rem), (pointer: coarse)",
		"@media (max-width: 44rem)",
		"@media (max-width: 40rem)",
		"@media (hover: none), (pointer: coarse)",
		"font-size: 1rem;",
		"min-height: 44px;",
		"min-width: 44px;",
		"touch-action: none;",
		"overflow-x: auto;",
		"env(safe-area-inset-bottom)",
		"grid-template-columns: repeat(3, minmax(0, 1fr));",
		"opacity: 0.92;",
		".vnc-frame.vnc-expanded",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css is missing mobile guard %q", want)
		}
	}

	layout := readWebAsset(t, "templates/layout.html")
	if !strings.Contains(layout, "viewport-fit=cover") {
		t.Error("layout.html viewport meta is missing viewport-fit=cover")
	}
	if !strings.Contains(layout, `class="topbar-links"`) {
		t.Error("layout.html is missing the scrollable .topbar-links wrapper")
	}
}

func TestRunsTemplateSupportsStackedDetailRows(t *testing.T) {
	runs := readWebAsset(t, "templates/runs.html")
	for _, want := range []string{
		`class="runs-entry"`,
		`class="runs-detail-row"`,
		`class="runs-spacer"`,
		`data-label="Started"`,
		`data-label="Outcome"`,
		`data-label="Downloaded"`,
	} {
		if !strings.Contains(runs, want) {
			t.Errorf("runs.html is missing %q for stacked mobile rows", want)
		}
	}

	css := readWebAsset(t, "static/app.css")
	if !strings.Contains(css, "table.runs td.runs-spacer {\n    display: none;") {
		t.Error("app.css does not hide .runs-spacer when runs stack on narrow screens")
	}
}

func TestViewersAndTouchScriptsHaveMobileSupport(t *testing.T) {
	for _, path := range []string{"static/viewer.js", "static/vault.js"} {
		src := readWebAsset(t, path)
		for _, want := range []string{
			"playsInline = true",
			`setAttribute("playsinline", "")`,
			`event.pointerType`,
			`"touch"`,
			"pinch",
			"lastTap",
		} {
			if !strings.Contains(src, want) {
				t.Errorf("%s is missing %q", path, want)
			}
		}
	}

	albumsJS := readWebAsset(t, "static/albums.js")
	if !strings.Contains(albumsJS, `mode.value === "none"`) {
		t.Error("albums.js should only auto-submit the library mode select when turning backup off")
	}

	timelineJS := readWebAsset(t, "static/timeline.js")
	for _, want := range []string{
		`setAttribute("role", "slider")`,
		`setAttribute("tabindex", "0")`,
		`event.pointerType === "touch"`,
		`event.type === "pointercancel"`,
		"ArrowDown",
		"ArrowUp",
	} {
		if !strings.Contains(timelineJS, want) {
			t.Errorf("timeline.js is missing %q", want)
		}
	}

	gridJS := readWebAsset(t, "static/grid.js")
	if !strings.Contains(gridJS, "data-range-toggle") {
		t.Error("grid.js is missing touch range-select toggle support")
	}

	albumHTML := readWebAsset(t, "templates/album.html")
	if !strings.Contains(albumHTML, "data-range-toggle") {
		t.Error("album.html is missing the touch Range select button")
	}

	reauthHTML := readWebAsset(t, "templates/reauth.html")
	if !strings.Contains(reauthHTML, "data-vnc-fullscreen") || !strings.Contains(reauthHTML, "/static/reauth.js") {
		t.Error("reauth.html is missing the mobile full-screen toggle")
	}
	reauthJS := readWebAsset(t, "static/reauth.js")
	if !strings.Contains(reauthJS, "vnc-expanded") || !strings.Contains(reauthJS, "requestFullscreen") {
		t.Error("reauth.js is missing overlay fallback or native fullscreen support")
	}
}

func TestMobileNoHorizontalOverflow(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := newVaultTestServer(t)
	inventALibrary(t, server)
	// Fast thumbnail bytes so layout testing across 3 viewports × 12 pages doesn't spend minutes
	// painting 800×600 gradients in software.
	server.images = staticThumbFetcher(makeTestJPEG(t, 16, 16))
	// Seed a long-named album and bundle plus review item to stress narrow layouts.
	now := time.Now()
	seedAlbums(t, server,
		store.Album{
			ID:        "album-long-title",
			Title:     "SupercalifragilisticexpialidociousSummerVacationWithoutSpacesInTheMiddle2026",
			ItemCount: 12,
			Kind:      store.AlbumOwned,
			CreatedAt: now,
		},
		store.Album{
			ID:        "bundle-long",
			Kind:      store.AlbumBundle,
			OwnerName: "AlexandraWithAVeryLongNameThatMustWrapCleanlyOnPhones",
			ItemCount: 5,
			CreatedAt: now,
		},
	)
	if err := server.store.SetAlbumSyncMode("album-long-title", store.SyncPicked); err != nil {
		t.Fatalf("setting sync mode: %v", err)
	}
	seedPickedItem(t, server, "album-long-title", "review-mobile-1", now)
	flagNewForReview(t, server, "review-mobile-1")

	// Add a run with a long error string to verify detail row wrapping.
	runID, err := server.store.StartRun(now.Add(-2 * time.Hour))
	if err != nil {
		t.Fatalf("starting run: %v", err)
	}
	if err := server.store.FinishRun(store.SyncRun{
		ID:      runID,
		Outcome: store.OutcomeError,
		Listed:  42,
		Failed:  3,
		Error:   "https://example.invalid/very/long/path/without/spaces/abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz",
	}, now.Add(-time.Hour)); err != nil {
		t.Fatalf("finishing run: %v", err)
	}

	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()
	failOnScriptErrors(t, browser)

	viewports := []struct {
		name string
		w, h int64
	}{
		{name: "phone-360", w: 360, h: 800},
		{name: "phone-430", w: 430, h: 932},
		{name: "tablet-768", w: 768, h: 1024},
	}

	authPages := []string{
		"/",
		"/albums",
		"/albums?bundles=open",
		"/album/" + firstAlbumID,
		"/album/album-long-title",
		"/photos",
		"/runs",
		"/review",
		"/settings",
		"/reauth",
		"/vault",
	}

	for _, vp := range viewports {
		t.Run(vp.name, func(t *testing.T) {
			if err := chromedp.Run(browser,
				emulation.SetDeviceMetricsOverride(vp.w, vp.h, 2, vp.w <= 430),
			); err != nil {
				t.Fatalf("setting viewport %s: %v", vp.name, err)
			}

			// Check /login signed out first.
			checkNoOverflow(t, browser, site.URL+"/login", vp.w)
			logIn(t, browser, site.URL)

			for _, path := range authPages {
				checkNoOverflow(t, browser, site.URL+path, vp.w)
			}

			// On phone viewport, confirm the nav links sit in a single horizontal strip and inputs
			// are at least 16px to prevent iOS Safari zoom.
			if vp.w == 360 {
				var navWrapped bool
				var loginInputPx float64
				if err := chromedp.Run(browser,
					chromedp.Navigate(site.URL+"/settings"),
					chromedp.WaitVisible(".settings-form"),
					chromedp.Evaluate(`(() => {
						const links = document.querySelectorAll('.topbar-links a');
						if (links.length < 2) return false;
						const top = links[0].getBoundingClientRect().top;
						return Array.from(links).some((a) => Math.abs(a.getBoundingClientRect().top - top) > 2);
					})()`, &navWrapped),
					chromedp.Evaluate(`parseFloat(getComputedStyle(document.querySelector('input[type="text"]')).fontSize)`, &loginInputPx),
				); err != nil {
					t.Fatalf("measuring mobile nav and inputs: %v", err)
				}
				if navWrapped {
					t.Error("topbar links wrapped onto multiple rows on 360px phone")
				}
				if loginInputPx < 16 {
					t.Errorf("text input font-size is %.1fpx on 360px phone, want >= 16px", loginInputPx)
				}
			}

			// Clear cookies by logging out before next viewport checks /login.
			if err := chromedp.Run(browser,
				chromedp.Click(`.topbar form button`, chromedp.ByQuery),
				chromedp.WaitVisible(`input[name="password"]`),
			); err != nil {
				t.Fatalf("logging out: %v", err)
			}
		})
	}
}

func checkNoOverflow(t *testing.T, browser context.Context, url string, wantWidth int64) {
	t.Helper()
	pageCtx, cancel := context.WithTimeout(browser, 8*time.Second)
	defer cancel()
	var scrollW, innerW int
	var offenders []string
	if err := chromedp.Run(pageCtx,
		chromedp.Navigate(url),
		chromedp.WaitReady("main"),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`document.documentElement.scrollWidth`, &scrollW),
		chromedp.Evaluate(`window.innerWidth`, &innerW),
		chromedp.Evaluate(`(() => {
			const limit = window.innerWidth + 1;
			const bad = [];
			for (const el of document.querySelectorAll('main, main *, .topbar, .topbar-brand, .topbar form')) {
				if (el.closest('.topbar-links') || el.closest('.rail') || el.closest('[hidden]')) continue;
				const style = getComputedStyle(el);
				if (style.display === 'none' || style.visibility === 'hidden' || el.classList.contains('sr-only') || el.classList.contains('skip-link')) continue;
				const rect = el.getBoundingClientRect();
				if (rect.width === 0 || rect.height === 0) continue;
				if (rect.right > limit) {
					bad.push(el.tagName.toLowerCase() + (el.className && typeof el.className === 'string' ? '.' + el.className.trim().split(/\s+/).join('.') : '') + ' right=' + Math.round(rect.right));
					if (bad.length >= 6) break;
				}
			}
			return bad;
		})()`, &offenders),
	); err != nil {
		t.Errorf("checking %s at %dpx: %v", url, wantWidth, err)
		return
	}
	if scrollW > innerW {
		t.Errorf("%s overflows horizontally at %dpx: scrollWidth=%d innerWidth=%d", url, wantWidth, scrollW, innerW)
	}
	if len(offenders) > 0 {
		t.Errorf("%s has elements extending past %dpx: %v", url, wantWidth, offenders)
	}
}
