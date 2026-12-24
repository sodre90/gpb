package web

import (
	"context"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func browsePhone(t *testing.T, w *recognitionWorld) (context.Context, string) {
	t.Helper()
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}
	site := httptest.NewServer(w.handler)
	t.Cleanup(site.Close)
	browser, done := openBrowser(t)
	t.Cleanup(done)
	failOnScriptErrors(t, browser)
	if err := chromedp.Run(browser, emulation.SetDeviceMetricsOverride(360, 800, 2, true)); err != nil {
		t.Fatalf("setting a phone's viewport: %v", err)
	}
	logIn(t, browser, site.URL)
	return browser, site.URL
}

func evaluate[T any](t *testing.T, browser context.Context, script string) T {
	t.Helper()
	var result T
	if err := chromedp.Run(browser, chromedp.Evaluate(script, &result)); err != nil {
		t.Fatalf("evaluating %s: %v", script, err)
	}
	return result
}

func visit(t *testing.T, browser context.Context, url, waitFor string) {
	t.Helper()
	if err := chromedp.Run(browser, chromedp.Navigate(url), chromedp.WaitVisible(waitFor, chromedp.ByQuery)); err != nil {
		t.Fatalf("opening %s: %v", url, err)
	}
}

const everyPictureArrived = `Array.from(document.querySelectorAll('img.people-cover'))
	.every((img) => img.complete && img.naturalWidth > 0)`

func TestThePeoplePagesFitAPhone(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three", "four")
	ada := w.personIn("Adaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", map[int]int8{adasLook: 127}, "one")
	w.personIn("", map[int]int8{adasLook: 120, beasLook: 40}, "two", "three")
	w.personIn("Bea", map[int]int8{nobodyLook: 127}, "four")
	browser, site := browsePhone(t, w)

	for _, path := range []string{
		"/people", "/people?merge=" + number(ada), "/people?hidden=1",
		personPage(ada), personPage(ada) + "&pick=1", "/photos?find=dog", "/settings",
	} {
		checkNoOverflow(t, browser, site+path, 360)
	}

	visit(t, browser, site+"/people", ".people-grid")
	if err := chromedp.Run(browser, chromedp.Poll(everyPictureArrived, nil)); err != nil {
		t.Errorf("the covers never arrived: %v", err)
	}
	if !evaluate[bool](t, browser, `(() => {
		document.querySelector('[data-more-toggle], .tabbar-more, .tabbar button')?.click();
		const link = document.querySelector('.tabbar-sheet a[href="/people"]');
		return !!link && link.getBoundingClientRect().height >= 44;
	})()`) {
		t.Error("the More sheet of a phone does not offer People at a size a thumb can hit")
	}
}

func TestPeoplePersonHeaderOnAPhoneTakesPhotosAway(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one", "two", "three")
	browser, site := browsePhone(t, w)

	visit(t, browser, site+personPage(ada), ".people-head")
	for _, control := range []string{`.people-rename input`, `.people-rename button`, `.people-head .actions button`,
		`.people-head .actions a[href^="/people?merge"]`, `.people-head .actions a[href$="pick=1"]`} {
		fits := evaluate[bool](t, browser, `(() => {
			const box = document.querySelector('`+control+`').getBoundingClientRect();
			return box.left >= 0 && box.right <= window.innerWidth && box.height >= 40;
		})()`)
		if !fits {
			t.Errorf("%s is off the side of the phone or too small to hit", control)
		}
	}

	if err := chromedp.Run(browser,
		chromedp.Click(`.people-head a[href$="pick=1"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.grid-ticktools`, chromedp.ByQuery),
		chromedp.Click(`.grid-cell[data-key="two"] img`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("ticking a photo: %v", err)
	}
	if ticked := evaluate[[]string](t, browser,
		`Array.from(document.querySelectorAll('input[name="media_key"]:checked'), (box) => box.value)`); !slices.Equal(ticked, []string{"two"}) {
		t.Fatalf("a tap on a photo ticked %v", ticked)
	}
	if evaluate[bool](t, browser, `!!document.querySelector('dialog.viewer[open]')`) {
		t.Error("a tap meant to tick opened the viewer")
	}

	if err := chromedp.Run(browser,
		chromedp.Click(`.people-picktools button[type="submit"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.banner.success`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("saying it is not them: %v", err)
	}
	if left := evaluate[[]string](t, browser,
		`Array.from(document.querySelectorAll('.grid-cell[data-key]'), (cell) => cell.dataset.key)`); !slices.Equal(left, []string{"one", "three"}) {
		t.Errorf("Ada's photos are %v after taking two away", left)
	}
}

// The timeline lays a grid out by month, which would undo the order a search came in.
func TestTheTimelineLeavesSearchResultsAsTheyCame(t *testing.T) {
	w := searchableWorld(t)
	browser, site := browsePhone(t, w)

	visit(t, browser, site+"/photos?find=dog", ".grid-cell")

	laidOut := evaluate[[]string](t, browser,
		`Array.from(document.querySelectorAll('.grid-cell[data-key]'), (cell) => cell.dataset.key)`)
	if !slices.Equal(laidOut, []string{"dog", "beachdog", "cat"}) {
		t.Errorf("the results are laid out as %v", laidOut)
	}
	if evaluate[bool](t, browser, `!!document.querySelector('.grid.timeline, .rail')`) {
		t.Error("the search results were given months and a rail")
	}
	if !evaluate[bool](t, browser, `(() => {
		const what = document.querySelector('#find').getBoundingClientRect();
		const where = document.querySelector('#place').getBoundingClientRect();
		return where.top > what.bottom && what.width > 280 && where.width > 280;
	})()`) {
		t.Error("What and Where do not stack at full width on a phone")
	}
}
