package web

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const (
	panelNames  = `Array.from(document.querySelectorAll('.viewer-info-name'), (name) => name.textContent)`
	panelText   = `document.querySelector('.viewer-info').textContent`
	panelShown  = `!document.querySelector('.viewer-info').hidden`
	infoPressed = `document.querySelector('[data-info-toggle]').getAttribute('aria-expanded')`
	viewerOpen  = `!!document.querySelector('dialog.viewer[open]')`
	// The browser tells a dialog it was closed only with its next frame, and the viewer tidies up then.
	viewerPutAway = `!document.querySelector('dialog.viewer[open]') && !document.querySelector('.viewer-stage').firstChild`

	notLookedYet    = "gpb has not looked for people in this photo yet."
	notDescribedYet = "gpb has not described this photo yet."
)

// browseViewer is a desktop window on the Photos page, served by the handler given so that a test
// can watch or answer some requests itself.
func browseViewer(t *testing.T, w *recognitionWorld, handler http.Handler) (context.Context, string) {
	t.Helper()
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}
	w.server.images = paintedThumbnails{}
	site := httptest.NewServer(handler)
	t.Cleanup(site.Close)
	browser, done := openBrowser(t)
	t.Cleanup(done)
	failOnScriptErrors(t, browser)
	logIn(t, browser, site.URL)
	return browser, site.URL
}

func openPhoto(t *testing.T, browser context.Context, site, key string) {
	t.Helper()
	visit(t, browser, site+"/photos", ".grid-cell[data-key]")
	clickOn(t, browser, `.grid-cell[data-key="`+key+`"] img`)
	pollFor(t, browser, "the viewer", viewerOpen)
}

func clickOn(t *testing.T, browser context.Context, selector string) {
	t.Helper()
	if err := chromedp.Run(browser, chromedp.Click(selector, chromedp.ByQuery)); err != nil {
		t.Fatalf("clicking %s: %v", selector, err)
	}
}

func press(t *testing.T, browser context.Context, key string) {
	t.Helper()
	if err := chromedp.Run(browser, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("pressing a key: %v", err)
	}
}

func pollFor(t *testing.T, browser context.Context, what, condition string) {
	t.Helper()
	if err := chromedp.Run(browser, chromedp.Poll(condition, nil, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

func waitForNames(t *testing.T, browser context.Context, names ...string) {
	t.Helper()
	listed := strconv.Quote(strings.Join(names, "|"))
	pollFor(t, browser, "the panel to name "+listed, panelNames+`.join('|') === `+listed)
}

func waitForPanelSaying(t *testing.T, browser context.Context, sentence string) {
	t.Helper()
	pollFor(t, browser, "the panel to say "+strconv.Quote(sentence),
		panelText+` === `+strconv.Quote(sentence))
}

func TestTheViewerInfoPanelFollowsThePhoto(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	w.personIn("", map[int]int8{beasLook: 127}, "two")
	var asked atomic.Int32
	browser, site := browseViewer(t, w, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == infoPath("one") || r.URL.Path == infoPath("two") || r.URL.Path == infoPath("three") {
			asked.Add(1)
		}
		w.handler.ServeHTTP(rw, r)
	}))

	openPhoto(t, browser, site, "one")
	press(t, browser, kb.ArrowRight)
	press(t, browser, kb.ArrowLeft)
	if evaluate[bool](t, browser, panelShown) || evaluate[string](t, browser, infoPressed) != "false" || asked.Load() != 0 {
		t.Fatalf("with the panel closed it is shown, or pressed, or %d answers were asked for", asked.Load())
	}

	clickOn(t, browser, "[data-info-toggle]")
	waitForNames(t, browser, "Ada")
	if evaluate[string](t, browser, infoPressed) != "true" || !evaluate[bool](t, browser, panelShown) {
		t.Error("the button does not say that the panel is open")
	}
	if live := evaluate[string](t, browser, `document.querySelector('.viewer-info').getAttribute('aria-live')`); live != "polite" {
		t.Errorf("aria-live = %q", live)
	}
	if href := evaluate[string](t, browser, `document.querySelector('.viewer-info-person').getAttribute('href')`); href != personPage(ada) {
		t.Errorf("the link leads to %q, want %q", href, personPage(ada))
	}
	pollFor(t, browser, "the cover", `(() => {
		const cover = document.querySelector('img.viewer-info-cover');
		return !!cover && cover.complete && cover.naturalWidth > 0;
	})()`)

	press(t, browser, kb.ArrowRight)
	waitForNames(t, browser, personLabel(""))
	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, notLookedYet)

	press(t, browser, kb.ArrowLeft)
	waitForNames(t, browser, personLabel(""))
	evaluate[bool](t, browser, `(document.querySelector('.viewer-info-person').focus(), true)`)
	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, notLookedYet)
	press(t, browser, kb.ArrowLeft)
	waitForNames(t, browser, personLabel(""))

	corner := evaluate[[]float64](t, browser, `(() => {
		const box = document.querySelector('.viewer-info').getBoundingClientRect();
		return [box.left + 4, box.top + 4];
	})()`)
	if err := chromedp.Run(browser, chromedp.MouseClickXY(corner[0], corner[1])); err != nil {
		t.Fatalf("clicking inside the panel: %v", err)
	}
	if !evaluate[bool](t, browser, viewerOpen) || !evaluate[bool](t, browser, panelShown) {
		t.Fatal("a click inside the panel closed something")
	}

	clickOn(t, browser, "[data-info-toggle]")
	if evaluate[bool](t, browser, panelShown) || evaluate[string](t, browser, infoPressed) != "false" {
		t.Error("pressing Info again did not close the panel")
	}
	clickOn(t, browser, "[data-info-toggle]")
	clickOn(t, browser, ".viewer-close")
	pollFor(t, browser, "the viewer to close", viewerPutAway)
	clickOn(t, browser, `.grid-cell[data-key="one"] img`)
	pollFor(t, browser, "the viewer again", viewerOpen)
	if evaluate[bool](t, browser, panelShown) || evaluate[string](t, browser, infoPressed) != "false" {
		t.Error("closing the viewer did not close the panel")
	}

	clickOn(t, browser, "[data-info-toggle]")
	waitForNames(t, browser, "Ada")
	clickOn(t, browser, ".viewer-info-person")
	if err := chromedp.Run(browser, chromedp.WaitVisible(".people-head", chromedp.ByQuery)); err != nil {
		t.Fatalf("following the link: %v", err)
	}
	if at := evaluate[string](t, browser, `location.pathname + location.search`); at != personPage(ada) {
		t.Errorf("the link led to %q, want %q", at, personPage(ada))
	}
}

func TestAViewerInfoAnswerThatComesLateIsNotShown(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one", "two", "three")
	w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
	w.personIn("Bea", map[int]int8{beasLook: 127}, "two")
	held := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(held) })
	browser, site := browseViewer(t, w, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == infoPath("two") {
			<-held
		}
		w.handler.ServeHTTP(rw, r)
	}))
	defer letGo()

	openPhoto(t, browser, site, "one")
	clickOn(t, browser, "[data-info-toggle]")
	waitForNames(t, browser, "Ada")

	press(t, browser, kb.ArrowRight)
	if names := evaluate[[]string](t, browser, panelNames); len(names) != 0 {
		t.Errorf("the second photo still has %q under it from the first", names)
	}
	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, notLookedYet)

	letGo()
	pollFor(t, browser, "the late answer",
		`performance.getEntriesByName(`+strconv.Quote(site+infoPath("two"))+`).length === 1`)
	time.Sleep(200 * time.Millisecond)
	if said := evaluate[string](t, browser, panelText); said != notLookedYet {
		t.Errorf("the second photo's late answer is under the third: %q", said)
	}
}

func TestTheViewerInfoPanelShowsAnyAnswerAsText(t *testing.T) {
	const markup = `<img src=x onerror=alert(1)>`
	w := newRecognitionWorld(t)
	w.backUp("markup", "described", "broken", "empty", "gone", "expired")
	w.personIn(markup, map[int]int8{adasLook: 127}, "markup")
	w.lookedAt("empty", faceModelInTests, true)

	answers := map[string]struct {
		code int
		body string
	}{
		infoPath("described"): {http.StatusOK, `{"description":"<b>A sign</b> reading ` +
			`<img src=x onerror=alert(2)>","people":[{"id":9,"name":"","photos":1,"hidden":false}],"people_state":"done"}`},
		infoPath("broken"):  {http.StatusInternalServerError, `{"error":"that could not be done"}`},
		infoPath("gone"):    {http.StatusNotFound, `{"error":"there is no such photo"}`},
		infoPath("expired"): {http.StatusUnauthorized, `{"error":"not authenticated"}`},
	}
	signInAsked := make(chan url.Values, 1)
	browser, site := browseViewer(t, w, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if answer, mine := answers[r.URL.Path]; mine {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(answer.code)
			io.WriteString(rw, answer.body)
			return
		}
		if r.URL.Path == "/login" && r.URL.Query().Has("next") {
			select {
			case signInAsked <- r.URL.Query():
			default:
			}
		}
		w.handler.ServeHTTP(rw, r)
	}))
	var alerted atomic.Bool
	chromedp.ListenTarget(browser, func(event any) {
		if _, opened := event.(*page.EventJavascriptDialogOpening); opened {
			alerted.Store(true)
			go chromedp.Run(browser, page.HandleJavaScriptDialog(true))
		}
	})

	openPhoto(t, browser, site, "markup")
	clickOn(t, browser, "[data-info-toggle]")
	waitForNames(t, browser, markup)

	press(t, browser, kb.ArrowRight)
	waitForNames(t, browser, personLabel(""))
	if !evaluate[bool](t, browser, `(() => {
		const panel = document.querySelector('.viewer-info');
		const description = panel.firstElementChild;
		return description.className === 'viewer-info-description' &&
			description.textContent === '<b>A sign</b> reading <img src=x onerror=alert(2)>' &&
			!panel.querySelector('b, img') && !!panel.querySelector('span.viewer-info-cover');
	})()`) {
		t.Error("the description does not come first as plain text, or the person without a cover has no placeholder")
	}

	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, "The information about this photo could not be loaded.")
	for range 2 {
		press(t, browser, kb.ArrowRight)
		waitForPanelSaying(t, browser, "gpb knows nothing more about this photo.")
	}
	if alerted.Load() {
		t.Error("something in a name or a description ran")
	}

	press(t, browser, kb.ArrowRight)
	select {
	case asked := <-signInAsked:
		if asked.Get("next") != "/photos" {
			t.Errorf("sent to sign in with next=%q", asked.Get("next"))
		}
	case <-time.After(10 * time.Second):
		t.Error("an answer of 401 did not lead to the login page")
	}
}

func TestTheViewerInfoPanelShowsTheDescriptionOrSaysThereIsNoneYet(t *testing.T) {
	const markup = `A sign reading <img src=x onerror=alert(1)> <b>in bold</b>`
	w := newRecognitionWorld(t, describing)
	w.backUp("waiting", "described", "vain")
	w.personIn("Ada", map[int]int8{adasLook: 127}, "waiting")
	w.lookedAt("described", faceModelInTests, true)
	w.lookedAt("vain", faceModelInTests, true)
	w.described("described", markup)
	w.failedToDescribe("vain")
	browser, site := browseViewer(t, w, w.handler)
	var alerted atomic.Bool
	chromedp.ListenTarget(browser, func(event any) {
		if _, opened := event.(*page.EventJavascriptDialogOpening); opened {
			alerted.Store(true)
			go chromedp.Run(browser, page.HandleJavaScriptDialog(true))
		}
	})

	openPhoto(t, browser, site, "waiting")
	clickOn(t, browser, "[data-info-toggle]")
	waitForNames(t, browser, "Ada")
	if !evaluate[bool](t, browser, `(() => {
		const first = document.querySelector('.viewer-info').firstElementChild;
		return first.textContent === `+strconv.Quote(notDescribedYet)+` &&
			first.nextElementSibling.className === 'viewer-info-people';
	})()`) {
		t.Errorf("the panel says %q, want the waiting sentence above the people", evaluate[string](t, browser, panelText))
	}

	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, markup)
	if evaluate[bool](t, browser, `!!document.querySelector('.viewer-info img, .viewer-info b')`) || alerted.Load() {
		t.Error("the description was not shown as text")
	}

	press(t, browser, kb.ArrowRight)
	waitForPanelSaying(t, browser, "gpb knows nothing more about this photo.")
}

func TestTheViewerInfoPanelFitsAPhone(t *testing.T) {
	w := newRecognitionWorld(t)
	w.server.images = paintedThumbnails{}
	w.server.inContainer = func() bool { return false }
	initialized := localPostForm(w.handler, "/vault/init",
		url.Values{"passphrase": {testVaultPass}, "confirm": {testVaultPass}}, w.cookie)
	if initialized.Code != http.StatusSeeOther {
		t.Fatalf("setting up the vault returned %d", initialized.Code)
	}
	w.backUp("one")
	paintPortraitLargerThanAPhone(t, filepath.Join(w.server.cfg.PoolDir(), "one.jpg"))
	for i := range 8 {
		name := "Somebody with a long name, number " + strconv.Itoa(i)
		w.personIn(name, map[int]int8{adasLook: 127}, "one")
	}
	browser, site := browsePhone(t, w)
	if err := chromedp.Run(browser, emulation.SetDeviceMetricsOverride(390, 844, 2, true)); err != nil {
		t.Fatalf("setting the viewport: %v", err)
	}

	openPhoto(t, browser, site, "one")
	clickOn(t, browser, "[data-info-toggle]")
	pollFor(t, browser, "all eight", panelNames+`.length === 8`)
	pollFor(t, browser, "the photo", `(() => {
		const photo = document.querySelector('.viewer-stage img');
		return !!photo && photo.complete && photo.naturalWidth > 0;
	})()`)

	checkTheViewerFitsThePhone(t, browser, "with the panel open")
	if !evaluate[bool](t, browser, `(() => {
		const panel = document.querySelector('.viewer-info');
		return panel.scrollHeight > panel.clientHeight && getComputedStyle(panel).overflowY === 'auto';
	})()`) {
		t.Error("eight people do not scroll inside a capped panel")
	}
	checkInfoSitsNextToVault(t, browser, "with the vault closed")

	clickOn(t, browser, "[data-vault-toggle]")
	checkTheViewerFitsThePhone(t, browser, "with the vault's choices open")
	checkInfoSitsNextToVault(t, browser, "with the vault's choices open")
	clickOn(t, browser, "[data-vault-move-ask]")
	checkTheViewerFitsThePhone(t, browser, "with the vault asking to confirm")
	checkInfoSitsNextToVault(t, browser, "with the vault asking to confirm")
}

func checkInfoSitsNextToVault(t *testing.T, browser context.Context, when string) {
	t.Helper()
	if !evaluate[bool](t, browser, `(() => {
		const info = document.querySelector('[data-info-toggle]').getBoundingClientRect();
		const vault = document.querySelector('[data-vault-toggle]').getBoundingClientRect();
		return vault.left - info.right >= 0 && vault.left - info.right < 16 && Math.abs(info.top - vault.top) < 1;
	})()`) {
		t.Errorf("%s: Info and Vault are not next to each other", when)
	}
}

func paintPortraitLargerThanAPhone(t *testing.T, path string) {
	t.Helper()
	portrait := image.NewRGBA(image.Rect(0, 0, 2000, 3000))
	draw.Draw(portrait, portrait.Bounds(), image.NewUniform(color.RGBA{R: 60, G: 90, B: 160, A: 255}),
		image.Point{}, draw.Src)
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := jpeg.Encode(file, portrait, nil); err != nil {
		t.Fatal(err)
	}
}

func checkTheViewerFitsThePhone(t *testing.T, browser context.Context, when string) {
	t.Helper()
	wrong := evaluate[[]string](t, browser, `(() => {
		const wrong = [];
		const box = (element) => element.getBoundingClientRect();
		const dialog = document.querySelector('dialog.viewer');
		const stage = box(document.querySelector('.viewer-stage'));
		const photo = box(document.querySelector('.viewer-stage img'));
		const panel = document.querySelector('.viewer-info');
		for (const [what, element] of [['the page', document.documentElement], ['the viewer', dialog], ['the panel', panel]]) {
			if (element.scrollWidth > element.clientWidth) wrong.push(what + ' overflows sideways');
		}
		for (const element of dialog.querySelectorAll('button, .viewer-info, .viewer-stage img, figcaption')) {
			const drawn = box(element);
			if (drawn.width === 0) continue;
			if (drawn.left < 0 || drawn.right > 390 || drawn.top < 0 || drawn.bottom > 844) {
				wrong.push((element.textContent.trim() || element.className || element.tagName) + ' is outside the window');
			}
		}
		for (const element of dialog.querySelectorAll('button, .viewer-info-person')) {
			const drawn = box(element);
			if (drawn.width > 0 && drawn.height < 44) wrong.push(element.textContent.trim() + ' is under 44px high');
		}
		if (stage.height <= box(panel).height) wrong.push('the photo has less room than the panel');
		if (photo.height < 100 || photo.bottom > stage.bottom + 1) wrong.push('the photo does not fit its stage');
		if (box(panel).top < stage.bottom) wrong.push('the panel lies over the photo');
		return wrong;
	})()`)
	if len(wrong) != 0 {
		t.Errorf("%s: %q", when, wrong)
	}
}
