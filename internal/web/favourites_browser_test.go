package web

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"gpb/internal/store"
	"gpb/internal/vault"
)

// Starring saves without reloading, and the star has to be the same star the next page draws
// from the server. Neither is a question the rendered HTML answers on its own: the POST route
// can pass while the click on the cell ticks the photo instead, or reloads the grid under the
// reader's scroll.
//
//	GPB_BROWSER=1 go test ./internal/web/ -run StarSavesInPlace
func TestAlbumItemStarSavesInPlaceAndFiltersInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := testServer(t)
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday", ItemCount: 2})
	keys := seedItems(t, server, "holiday", 2)

	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()

	var jsErrors []string
	chromedp.ListenTarget(browser, func(ev any) {
		if e, ok := ev.(*runtime.EventExceptionThrown); ok {
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})
	logIn(t, browser, site.URL)

	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/album/holiday"),
		chromedp.WaitVisible(".grid-cell"),
		chromedp.Poll(`document.readyState === "complete" && document.getElementById("grid")?.dataset.wired === "true"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate(`window.neverReloaded = true`, nil),
		chromedp.Evaluate(`document.querySelector(".grid-cell .grid-star").click()`, nil),
		chromedp.Poll(`document.querySelector(".grid-cell .grid-star").getAttribute("aria-pressed") === "true"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("starring an item in the album grid: %v", err)
	}

	item, err := server.store.Item(keys[0])
	if err != nil {
		t.Fatalf("reading the starred item: %v", err)
	}
	if !item.Favourite {
		t.Fatal("clicking the star did not record the favourite on the server")
	}

	var restingOpacity string
	if err := chromedp.Run(browser,
		// The global button rule fades opacity over 150ms; poll until the star has settled.
		chromedp.Poll(`getComputedStyle(document.querySelector(".grid-cell .grid-star")).opacity === "1"`, nil,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`getComputedStyle(document.querySelector(".grid-cell .grid-star")).opacity`, &restingOpacity),
	); err != nil {
		t.Fatalf("measuring the star at rest: %v", err)
	}
	if restingOpacity != "1" {
		t.Errorf("the starred photo's star rests at opacity %s, so on a desktop it is invisible until hover", restingOpacity)
	}

	var kept bool
	if err := chromedp.Run(browser, chromedp.Evaluate(`window.neverReloaded === true`, &kept)); err != nil {
		t.Fatalf("asking whether the page reloaded: %v", err)
	}
	if !kept {
		t.Error("starring an item reloaded the album page")
	}

	var shown []string
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/album/holiday?favourites=only"),
		chromedp.WaitVisible(".grid-cell"),
		chromedp.Evaluate(`Array.from(document.querySelectorAll(".grid-cell")).map((cell) => cell.dataset.key)`, &shown),
	); err != nil {
		t.Fatalf("opening the filtered album: %v", err)
	}
	if len(shown) != 1 || shown[0] != keys[0] {
		t.Errorf("the filtered album shows %v, want only %s", shown, keys[0])
	}
	if len(jsErrors) > 0 {
		t.Errorf("the album page raised JavaScript errors: %v", jsErrors)
	}
}

func TestVaultItemStarSavesInPlaceAndFiltersInBrowser(t *testing.T) {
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
		if e, ok := ev.(*runtime.EventExceptionThrown); ok {
			jsErrors = append(jsErrors, e.ExceptionDetails.Text)
		}
	})
	logIn(t, browser, site.URL)

	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(`#vault-init-passphrase`),
		chromedp.SendKeys(`#vault-init-passphrase`, testVaultPass),
		chromedp.SendKeys(`#vault-init-confirm`, testVaultPass),
		chromedp.Click(`form[action="/vault/init"] button[type="submit"]`),
		chromedp.WaitVisible(`form[action="/vault/upload"] [data-dropzone]`),
	); err != nil {
		t.Fatalf("initializing the vault in the browser: %v", err)
	}

	var cookies []*network.Cookie
	if err := chromedp.Run(browser, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = network.GetCookies().WithURLs([]string{site.URL}).Do(ctx)
		return err
	})); err != nil {
		t.Fatalf("reading the browser session cookie: %v", err)
	}
	var sessionID string
	for _, cookie := range cookies {
		if cookie.Name == server.sessionCookieName() {
			sessionID = cookie.Value
		}
	}
	if sessionID == "" {
		t.Fatal("the browser has no gpb session cookie")
	}
	sess, _, _, ok := server.vaultSessions.get(sessionID, 15*time.Minute)
	if !ok {
		t.Fatal("expected the browser's vault session to be unlocked")
	}
	addVaultMediaForTest(t, sess, "mountain.jpg", "image/jpeg", vault.KindPhoto, nil, nil)
	entry := addVaultMediaForTest(t, sess, "beach.jpg", "image/jpeg", vault.KindPhoto, nil, nil)

	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault"),
		chromedp.WaitVisible(".vault-cell"),
		chromedp.Poll(`document.readyState === "complete"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate(`window.neverReloaded = true`, nil),
		chromedp.Evaluate(`document.querySelector(".vault-cell [data-vault-star]").click()`, nil),
		chromedp.Poll(`document.querySelector(".vault-cell [data-vault-star]").getAttribute("aria-pressed") === "true"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("starring a vault item: %v", err)
	}

	starred, err := sess.Get(entry.ID)
	if err != nil {
		t.Fatalf("reading the starred vault item: %v", err)
	}
	if !starred.Favourite {
		t.Fatal("clicking the vault star did not record the favourite")
	}

	var kept bool
	if err := chromedp.Run(browser, chromedp.Evaluate(`window.neverReloaded === true`, &kept)); err != nil {
		t.Fatalf("asking whether the vault page reloaded: %v", err)
	}
	if !kept {
		t.Error("starring a vault item reloaded the vault page")
	}

	var names []string
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/vault?favourites=only"),
		chromedp.WaitVisible(".vault-cell"),
		chromedp.Evaluate(`Array.from(document.querySelectorAll(".vault-cell")).map((cell) => cell.dataset.filename)`, &names),
	); err != nil {
		t.Fatalf("opening the filtered vault: %v", err)
	}
	if len(names) != 1 || names[0] != "beach.jpg" {
		t.Errorf("the filtered vault shows %v, want only beach.jpg", names)
	}
	if len(jsErrors) > 0 && strings.Contains(strings.Join(jsErrors, "\n"), "Uncaught") {
		t.Errorf("the vault page raised JavaScript errors: %v", jsErrors)
	}
}

// With the Save button taken over by the script, the first submit button left in the form is
// a photo's star. Enter on a focused photo checkbox must not reach it.
func TestEnterOnFocusedAlbumCheckboxDoesNotStarInBrowser(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := testServer(t)
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday", SyncMode: store.SyncPicked})
	keys := seedItems(t, server, "holiday", 2)

	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()
	logIn(t, browser, site.URL)

	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/album/holiday"),
		chromedp.WaitVisible("#grid input[type=checkbox]"),
		chromedp.Poll(`document.readyState === "complete" && document.getElementById("grid")?.dataset.wired === "true"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate(`document.querySelector("#grid input[type=checkbox]").focus()`, nil),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("pressing Enter on a focused photo checkbox: %v", err)
	}

	item, err := server.store.Item(keys[0])
	if err != nil {
		t.Fatalf("reading the first item: %v", err)
	}
	if item.Favourite {
		t.Error("pressing Enter on a focused photo checkbox starred the first photo in the grid")
	}
}
