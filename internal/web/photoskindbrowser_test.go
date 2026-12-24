package web

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// The timeline fetches its own windows of cells, so a filter that only narrowed the first page
// would let photos back in as soon as somebody scrolled.
//
//	GPB_BROWSER=1 go test ./internal/web/ -run Timeline
func TestTheTimelineHoldsOnlyVideosHoweverFarItIsScrolled(t *testing.T) {
	if os.Getenv("GPB_BROWSER") == "" {
		t.Skip("set GPB_BROWSER=1 to drive a real browser")
	}
	server, _ := testServer(t)
	newest := time.Now().Add(-time.Hour)
	const videos = 400
	for i := range videos {
		seedLooseVideo(t, server, "clip-"+newest.Add(-time.Duration(i)*7*24*time.Hour).Format("20060102"), newest.Add(-time.Duration(i)*7*24*time.Hour))
		seedLooseItem(t, server, "still-"+newest.Add(-time.Duration(i)*7*24*time.Hour).Format("20060102"), newest.Add(-time.Duration(i)*7*24*time.Hour))
	}
	site := httptest.NewServer(server.Handler())
	defer site.Close()
	browser, done := openBrowser(t)
	defer done()
	logIn(t, browser, site.URL)
	failOnScriptErrors(t, browser)

	var total string
	var clips, stills, furthest int
	if err := chromedp.Run(browser,
		chromedp.Navigate(site.URL+"/photos"),
		chromedp.Click(`.kinds a[href="/photos?kind=video"]`),
		chromedp.WaitVisible(`.kinds a[href="/photos?kind=video"][aria-current]`),
		chromedp.WaitVisible(".grid.timeline .grid-cell[data-key]"),
		chromedp.AttributeValue("#grid", "data-total", &total, nil),
		chromedp.Evaluate(dragTheRailTo(0.8), nil),
		chromedp.Sleep(time.Second),
		chromedp.Evaluate(`document.querySelectorAll('#grid .grid-cell[data-key^="clip-"]').length`, &clips),
		chromedp.Evaluate(`document.querySelectorAll('#grid .grid-cell[data-key^="still-"]').length`, &stills),
		chromedp.Evaluate(`Math.max(...[...document.querySelectorAll('#grid .grid-cell[data-key]')].map(cell => Number(cell.dataset.index)))`, &furthest),
	); err != nil {
		t.Fatalf("scrolling the videos: %v", err)
	}
	if furthest < pageSize {
		t.Fatalf("the furthest cell is number %d, which the page drew itself; no fetched window was checked", furthest)
	}
	if total != "400" || clips == 0 || stills != 0 {
		t.Errorf("far down the videos there are %d videos and %d photos, of %s; want videos alone, of %d", clips, stills, total, videos)
	}
}
