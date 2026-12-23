package web

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"gpb/internal/store"
)

// Starring saves without leaving the page, and the row it replaces has to stay part of the page
// afterwards — the search box beside it goes on searching the same table. Neither is a question
// the rendered HTML can answer: the server's reply is right in both cases, and the browser is
// where it either works or does not.
//
//	GPB_BROWSER=1 go test ./internal/web/ -run AlbumsPage
func TestTheAlbumsPageStarsARowAndGoesOnFindingIt(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := testServer(t)
	// Alps sorts last of the three, so its arriving first afterwards is the star's doing.
	seedAlbums(t, server,
		store.Album{ID: "alps", Title: "Alps"},
		store.Album{ID: "barcelona", Title: "Barcelona"},
		store.Album{ID: "zermatt", Title: "Zermatt"})

	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()
	logIn(t, browser, site.URL)

	const starOnAlps = `tr[data-title="Alps"] .albums-star button`
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/albums"),
		chromedp.WaitVisible("table.albums tbody tr"),
		// A page that reloaded loses this, which is the only difference between saving in place
		// and posting the form the way a scriptless browser would.
		chromedp.Evaluate(`window.neverReloaded = true`, nil),
		chromedp.Click(starOnAlps, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("starring an album: %v", err)
	}

	if err := chromedp.Run(browser, chromedp.Poll(
		`document.querySelector('`+starOnAlps+`').getAttribute("aria-pressed") === "true"`, nil,
		chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		t.Fatalf("the star never came back pressed, so the row on the page still reads as unstarred: %v", err)
	}

	var kept bool
	if err := chromedp.Run(browser,
		chromedp.Evaluate(`window.neverReloaded === true`, &kept)); err != nil {
		t.Fatalf("asking whether the page reloaded: %v", err)
	}
	if !kept {
		t.Error("starring an album reloaded the whole page, which on a list of 181 throws the reader back to the top")
	}

	// Searching for an album other than the one just starred: the replaced row is the one a
	// filter working from a list remembered at load would leave on screen.
	if err := chromedp.Run(browser, chromedp.SendKeys("#filter", "barcelona", chromedp.ByQuery)); err != nil {
		t.Fatalf("typing in the search box: %v", err)
	}

	var showing []string
	if err := chromedp.Run(browser, chromedp.Evaluate(`Array.from(
		document.querySelectorAll("table.albums tbody tr")).filter((row) => !row.hidden)
		.map((row) => row.dataset.title)`, &showing)); err != nil {
		t.Fatalf("reading the filtered list: %v", err)
	}
	if len(showing) != 1 || showing[0] != "Barcelona" {
		t.Errorf("searching for \"barcelona\" leaves %v on the page, want only Barcelona", showing)
	}

	// The row does not jump to the top the moment it is starred, any more than changing a backup
	// mode re-sorts the table under the reader's hands. The pin is what the next load is in.
	var order []string
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/albums"),
		chromedp.WaitVisible("table.albums tbody tr"),
		chromedp.Evaluate(`Array.from(document.querySelectorAll("table.albums tbody tr"))
			.map((row) => row.dataset.title)`, &order),
	); err != nil {
		t.Fatalf("reloading the list: %v", err)
	}
	if len(order) == 0 || order[0] != "Alps" {
		t.Errorf("the reloaded list reads %v, want the starred album at the top of it", order)
	}
}

// The weekly walk is a qualification of the box above it, and reads as one only when it starts
// where that box's words do and fades while that box is off. Both are layout, which the HTML
// alone cannot show. It fades rather than being disabled: a disabled box is left out of the form,
// and saving with the nightly box off would quietly turn the weekly walk off with it.
// A local album's row has no backup mode form, and the script wires every row in one pass: one row
// it cannot read used to take the search box and every later row's saving down with it.
func TestTheAlbumsPageKeepsItsControlsBesideALocalAlbum(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := testServer(t)
	seedAlbums(t, server, store.Album{ID: "alps", Title: "Alps"})
	if _, err := server.store.CreateLocalAlbum("Printed scans", time.Now()); err != nil {
		t.Fatalf("creating a local album: %v", err)
	}
	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()
	logIn(t, browser, site.URL)

	const starOnTheLocalAlbum = `tr[data-title="Printed scans"] .albums-star button`
	var unsavedForms int
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/albums"),
		chromedp.WaitVisible("table.albums tbody tr"),
		chromedp.WaitVisible("#filterbox"),
		chromedp.WaitVisible("#album-scope"),
		// The script takes the Save button out of each row it has taken charge of.
		chromedp.Evaluate(`document.querySelectorAll(".mode-form button[type=submit]").length`, &unsavedForms),
		chromedp.Click(starOnTheLocalAlbum, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('`+starOnTheLocalAlbum+`').getAttribute("aria-pressed") === "true"`, nil,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(`[data-scope-filter="local"]`, chromedp.ByQuery),
		chromedp.WaitNotVisible(`tr[data-title="Alps"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("using the album list beside a local album: %v", err)
	}
	if unsavedForms != 0 {
		t.Errorf("%d rows were left without in-place saving", unsavedForms)
	}
}

func TestTheAlbumsPageHangsTheWeeklyWalkUnderTheBoxItQualifies(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}

	server, _ := testServer(t)
	site := httptest.NewServer(server.Handler())
	defer site.Close()

	browser, done := openBrowser(t)
	defer done()
	logIn(t, browser, site.URL)

	const offsetFromTheNightlyBoxsWords = `(() => {
		const nightly = document.querySelector('input[name="new_only"]');
		const words = document.createRange();
		words.selectNodeContents(nightly.nextSibling);
		const weekly = document.querySelector('input[name="weekly_full_walk"]');
		return weekly.getBoundingClientRect().left - words.getBoundingClientRect().left;
	})()`
	const weeklyOpacity = `Number(getComputedStyle(document.querySelector('.library-form-weekly')).opacity)`

	var offset, whileOff, whileOn float64
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/albums"),
		chromedp.WaitVisible(`input[name="new_only"]`, chromedp.ByQuery),
		chromedp.Evaluate(offsetFromTheNightlyBoxsWords, &offset),
		chromedp.Evaluate(weeklyOpacity, &whileOff),
		chromedp.Click(`input[name="new_only"]`, chromedp.ByQuery),
		chromedp.Evaluate(weeklyOpacity, &whileOn),
	); err != nil {
		t.Fatalf("measuring the library form: %v", err)
	}

	if offset < -1 || offset > 1 {
		t.Errorf("the weekly box starts %.1fpx from the words of the box it qualifies", offset)
	}
	if whileOff >= 1 {
		t.Error("the weekly walk is drawn at full strength while the nightly box it qualifies is off")
	}
	if whileOn != 1 {
		t.Errorf("with the nightly box ticked the weekly walk is still faded, at opacity %v", whileOn)
	}
}
