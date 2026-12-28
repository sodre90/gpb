package gphotos

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadFixture(t *testing.T, name string) any {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading the %s fixture: %v", name, err)
	}

	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("the %s fixture is not JSON: %v", name, err)
	}
	return payload
}

func TestDecodeAlbumPage(t *testing.T) {
	page, err := decodeAlbumPage(loadFixture(t, "albums.json"))
	if err != nil {
		t.Fatalf("decoding the album fixture: %v", err)
	}

	if len(page.Albums) != 5 {
		t.Fatalf("decoded %d albums, want 5", len(page.Albums))
	}
	if page.NextToken == "" {
		t.Error("the album page carried no continuation token")
	}

	first := page.Albums[0]
	if first.Title != "Test Album 1" {
		t.Errorf("first album title is %q", first.Title)
	}
	if first.ItemCount != 1150 {
		t.Errorf("first album item count is %d, want 1150", first.ItemCount)
	}
	if want := time.UnixMilli(1767270992307).UTC(); !first.CreatedAt.Equal(want) {
		t.Errorf("first album created at %s, want %s", first.CreatedAt, want)
	}
	if !strings.HasPrefix(first.CoverURL, "https://") {
		t.Errorf("first album cover URL is %q", first.CoverURL)
	}
}

// Untitled albums are real: 3 of the first 25 in the Phase 0 capture had a null title. A
// decoder that treated the title as required would reject a perfectly valid library.
func TestUntitledAlbumsSurviveDecoding(t *testing.T) {
	page, err := decodeAlbumPage(loadFixture(t, "albums.json"))
	if err != nil {
		t.Fatalf("decoding the album fixture: %v", err)
	}

	untitled := 0
	for _, album := range page.Albums {
		if album.Title == "" {
			untitled++
		}
		if album.ID == "" {
			t.Fatal("an album decoded without an id")
		}
	}
	if untitled != 2 {
		t.Errorf("decoded %d untitled albums, want 2", untitled)
	}
}

// Measured live on 2026-08-10: the entries the album listing marks with a 4 are not albums.
// Their own page is headed "Shared photos", their contents response carries no title, and they
// appear nowhere in the albums UI. Without this distinction the list calls 49 of a 181-entry
// library "untitled" as though the user had forgotten to name them.
func TestBundlesOfSharedPhotosAreNotCalledAlbums(t *testing.T) {
	page, err := decodeAlbumPage(loadFixture(t, "albums.json"))
	if err != nil {
		t.Fatalf("decoding the album fixture: %v", err)
	}

	bundles, bundleWithATitle, ownedWithout := 0, 0, 0
	for _, album := range page.Albums {
		switch {
		case album.Kind == AlbumBundle && album.Title != "":
			bundleWithATitle++
			bundles++
		case album.Kind == AlbumBundle:
			bundles++
		case album.Title == "":
			ownedWithout++
		}
	}

	if bundles != 2 {
		t.Errorf("decoded %d bundles, want 2", bundles)
	}
	if bundleWithATitle != 0 || ownedWithout != 0 {
		t.Errorf("the fixture no longer matches what was measured: %d bundles carry a title, "+
			"%d owned albums carry none", bundleWithATitle, ownedWithout)
	}
}

// Google names a bundle of shared photos nowhere, so whoever shared it is the only thing that
// tells one from the next. Measured 2026-08-10 the owner decoded on all 181 entries.
func TestAlbumsSayWhoTheyCameFrom(t *testing.T) {
	page, err := decodeAlbumPage(loadFixture(t, "albums.json"))
	if err != nil {
		t.Fatalf("decoding the album fixture: %v", err)
	}

	for _, album := range page.Albums {
		if album.Owner.ID == "" || album.Owner.Name == "" {
			t.Errorf("album %q decoded without an owner: %+v", album.Title, album.Owner)
		}
	}

	// The listing carries no flag for "this one is yours" — the owner's id is what says so, and
	// a fixture where every entry names the same person could not prove the decoder reads it.
	owners := map[string]bool{}
	for _, album := range page.Albums {
		owners[album.Owner.ID] = true
	}
	if len(owners) < 2 {
		t.Error("every entry decoded to the same owner, so this proves nothing")
	}
}

// The album listing is not the library. Measured live on 2026-08-10, this second listing
// returned 18 albums shared with the account — 3714 photos — that the album listing omits
// entirely, including the one the user reported as wrongly "untitled".
func TestSharedAlbumListingCarriesTitles(t *testing.T) {
	page, err := decodeSharedAlbumPage(loadFixture(t, "shared-albums.json"))
	if err != nil {
		t.Fatalf("decoding the shared album fixture: %v", err)
	}

	if len(page.Albums) != 3 {
		t.Fatalf("decoded %d shared albums, want 3", len(page.Albums))
	}
	if page.NextToken == "" {
		t.Error("the shared album page carried no continuation token")
	}

	first := page.Albums[0]
	if first.Title != "Album Shared With Me" {
		t.Errorf("first shared album title is %q", first.Title)
	}
	if first.ItemCount != 3 {
		t.Errorf("first shared album holds %d items, want 3", first.ItemCount)
	}
	if want := time.UnixMilli(1631443404613).UTC(); !first.CreatedAt.Equal(want) {
		t.Errorf("first shared album created at %s, want %s", first.CreatedAt, want)
	}
	if !strings.HasPrefix(first.CoverURL, "https://") {
		t.Errorf("first shared album cover URL is %q", first.CoverURL)
	}
}

// The record sits at the end of the entry, and the entry runs to 12 slots for an album this
// account owns against 9 for one shared with it. A decoder reading a fixed index would find
// the title of one and null for the other.
func TestSharedAlbumsDecodeAtEitherEntryLength(t *testing.T) {
	page, err := decodeSharedAlbumPage(loadFixture(t, "shared-albums.json"))
	if err != nil {
		t.Fatalf("decoding the shared album fixture: %v", err)
	}

	if owned := page.Albums[1]; owned.Title != "An Album I Own" || owned.ItemCount != 42 {
		t.Errorf("the longer entry decoded as %q with %d items", owned.Title, owned.ItemCount)
	}
	if untitled := page.Albums[2]; untitled.Title != "" || untitled.ItemCount != 7 {
		t.Errorf("an untitled shared album decoded as %q with %d items",
			untitled.Title, untitled.ItemCount)
	}
}

// Which of the two a shared-listing entry is cannot be read out of the entry, so the decoder
// must not guess: the caller decides from whether the album listing already claimed the id.
func TestTheSharedListingDoesNotClaimAKind(t *testing.T) {
	page, err := decodeSharedAlbumPage(loadFixture(t, "shared-albums.json"))
	if err != nil {
		t.Fatalf("decoding the shared album fixture: %v", err)
	}

	for _, album := range page.Albums {
		if album.Kind != "" {
			t.Errorf("the shared listing decoded a kind of %q", album.Kind)
		}
	}
}

func TestDecodeItemPage(t *testing.T) {
	page, err := decodeItemPage(loadFixture(t, "album-items.json"))
	if err != nil {
		t.Fatalf("decoding the item fixture: %v", err)
	}

	if len(page.Items) != 6 {
		t.Fatalf("decoded %d items, want 6", len(page.Items))
	}
	if page.NextToken != "" {
		t.Errorf("the fixture is the last page but reported the token %q", page.NextToken)
	}
	if page.AlbumTitle != "Test Album 2" {
		t.Errorf("album title decoded as %q", page.AlbumTitle)
	}

	first := page.Items[0]
	if first.Width != 4000 || first.Height != 3000 {
		t.Errorf("first item is %dx%d, want 4000x3000", first.Width, first.Height)
	}
	if want := time.UnixMilli(1785664382360).UTC(); !first.CapturedAt.Equal(want) {
		t.Errorf("first item captured at %s, want %s", first.CapturedAt, want)
	}
	if first.TimezoneOffset != 2*time.Hour {
		t.Errorf("first item timezone offset is %s, want 2h", first.TimezoneOffset)
	}
}

func TestVideosAreDistinguishedFromStills(t *testing.T) {
	page, err := decodeItemPage(loadFixture(t, "album-items.json"))
	if err != nil {
		t.Fatalf("decoding the item fixture: %v", err)
	}

	videos := 0
	for _, item := range page.Items {
		if !item.IsVideo {
			if item.Duration != 0 {
				t.Errorf("still %s carries a duration", item.MediaKey)
			}
			continue
		}
		videos++
		if item.Duration <= 0 {
			t.Errorf("video %s decoded without a duration", item.MediaKey)
		}
	}
	if videos != 2 {
		t.Errorf("found %d videos, want 2", videos)
	}
}

// The library listing keeps its entries and cursor in different slots from an album's, and
// nothing but position tells them apart — so the two pages need separate proof.
func TestDecodeTimelinePage(t *testing.T) {
	page, err := decodeTimelinePage(loadFixture(t, "timeline.json"))
	if err != nil {
		t.Fatalf("decoding the timeline fixture: %v", err)
	}

	if len(page.Items) != 8 {
		t.Fatalf("decoded %d items, want 8", len(page.Items))
	}
	if page.NextToken == "" {
		t.Error("the fixture is a first page of 122,331 but reported no continuation token")
	}

	newest := page.Items[0]
	if want := time.UnixMilli(1785662569974).UTC(); !newest.CapturedAt.Equal(want) {
		t.Errorf("first item captured at %s, want %s", newest.CapturedAt, want)
	}
	if newest.ThumbnailURL == "" {
		t.Error("first item decoded without a thumbnail")
	}

	videos := 0
	for _, item := range page.Items {
		if item.IsVideo {
			videos++
			if item.Duration <= 0 {
				t.Errorf("video %s decoded without a duration", item.MediaKey)
			}
		}
	}
	if videos != 2 {
		t.Errorf("found %d videos, want 2", videos)
	}
}

// The pool buckets by capture date, so an evening photo must not slide into the next day
// just because UTC did.
func TestLocalCaptureTimeUsesTheCameraTimezone(t *testing.T) {
	item := MediaItem{
		CapturedAt:     time.Date(2026, 8, 2, 22, 30, 0, 0, time.UTC),
		TimezoneOffset: 2 * time.Hour,
	}

	local := item.LocalCaptureTime()
	if local.Day() != 3 || local.Hour() != 0 {
		t.Errorf("local capture time is %s, want 2026-08-03 00:30 local", local)
	}
}

func TestDecodeDownloadURL(t *testing.T) {
	root := rootOf(loadFixture(t, "download-url.json"), downloadURLRPC)

	signed, ok := root.at(downloadURLIndex).text()
	if !ok || !strings.HasPrefix(signed, "https://") {
		t.Fatalf("the signed URL decoded as %q", signed)
	}

	signed, declined, err := decodeDownloadURL(loadFixture(t, "download-url.json"))
	if err != nil || declined || !strings.HasPrefix(signed, "https://") {
		t.Fatalf("decodeDownloadURL gave %q, declined %v, %v", signed, declined, err)
	}
}

func decodeJSON(t *testing.T, raw string) any {
	t.Helper()
	var payload any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("%s is not JSON: %v", raw, err)
	}
	return payload
}

// VrseUb answers a video added from mid-October 2026 in full but for the URL, and that one
// shape sends the download to pLFTfd. Every other surprise stays drift: falling back on it
// would hide the next protocol change behind a second RPC that might happen to answer.
func TestVrseUbDeclinesOnlyOnAnEmptyURLSlot(t *testing.T) {
	cases := map[string]struct {
		payload      string
		wantDeclined bool
	}{
		"a video's answer, skeleton as measured": {`[[1,2],null,[3],[4],{"1":true}]`, true},
		"a video in someone else's album, skeleton as measured": {
			`[[1,2],null,[3],[4],true,null,null,null,null,false,"s",null,"s",{"1":1,"2":2}]`, true},
		"an answer collapsed to nulls":       {`[null,null]`, false},
		"a number where the URL belongs":     {`[[1,2],42,[3]]`, false},
		"a URL that is not https":            {`[[1,2],"http://video-downloads.googleusercontent.com/x"]`, false},
		"an answer cut short before the URL": {`[[1,2]]`, false},
		"no array at all":                    {`{"1":null}`, false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, declined, err := decodeDownloadURL(decodeJSON(t, tc.payload))
			if declined != tc.wantDeclined {
				t.Fatalf("declined = %v, want %v", declined, tc.wantDeclined)
			}
			if !tc.wantDeclined && !errors.Is(err, ErrProtocolDrift) {
				t.Fatalf("got %v, want protocol drift", err)
			}
		})
	}
}

func TestDecodeFallbackDownloadURL(t *testing.T) {
	answer := decodeJSON(t, `["https://video-downloads.googleusercontent.com/ADGPM2k"]`)
	signed, err := signedURLAt(rootOf(answer, fallbackDownloadURLRPC).at(fallbackDownloadURLIndex))
	if err != nil || signed != "https://video-downloads.googleusercontent.com/ADGPM2k" {
		t.Fatalf("pLFTfd decoded as %q, %v", signed, err)
	}

	_, err = signedURLAt(rootOf(decodeJSON(t, `[null]`), fallbackDownloadURLRPC).at(fallbackDownloadURLIndex))
	if !errors.Is(err, ErrProtocolDrift) || !strings.Contains(err.Error(), "pLFTfd[0]") {
		t.Fatalf("an empty pLFTfd answer gave %v, want drift naming pLFTfd[0]", err)
	}
}

// scriptedRPCs answers each batchexecute call with the response scripted for its rpcid and
// records what was asked, so a test can see the whole conversation DownloadURL has.
type scriptedRPCs struct {
	answers map[string]func() *http.Response
	asked   *[]string
}

func (s scriptedRPCs) RoundTrip(request *http.Request) (*http.Response, error) {
	rpcID := request.URL.Query().Get("rpcids")
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}
	*s.asked = append(*s.asked, rpcID+" "+form.Get("f.req"))

	response := s.answers[rpcID]()
	response.Request = request
	return response, nil
}

func batchexecuteAnswer(rpcID, payload string) func() *http.Response {
	return func() *http.Response {
		frame, _ := json.Marshal([]any{[]any{"wrb.fr", rpcID, payload, nil, nil, nil, "generic"}})
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(")]}'\n\n" + string(frame)))}
	}
}

func bareStatus(code int) func() *http.Response {
	return func() *http.Response {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	}
}

// The decoders above decide; this checks the decision is acted on: a declined VrseUb answer
// becomes a second call, and the second call's failures keep the class the retry policy reads.
func TestDownloadURLAsksPLFTfdWhenVrseUbDeclines(t *testing.T) {
	declined := batchexecuteAnswer(downloadURLRPC, `[[1,2],null,[3],[4],{"1":true}]`)
	signedURL := "https://video-downloads.googleusercontent.com/ADGPM2k"

	cases := map[string]struct {
		fallback func() *http.Response
		check    func(t *testing.T, signed string, err error)
	}{
		"pLFTfd mints the URL": {batchexecuteAnswer(fallbackDownloadURLRPC, `["`+signedURL+`"]`),
			func(t *testing.T, signed string, err error) {
				if err != nil || signed != signedURL {
					t.Fatalf("got %q, %v", signed, err)
				}
			}},
		"pLFTfd is briefly unavailable": {bareStatus(http.StatusServiceUnavailable),
			func(t *testing.T, _ string, err error) {
				var httpErr *HTTPError
				if !errors.As(err, &httpErr) || !httpErr.Retryable() {
					t.Fatalf("got %v, want a retryable HTTP error", err)
				}
			}},
		"pLFTfd refuses the session": {bareStatus(http.StatusForbidden),
			func(t *testing.T, _ string, err error) {
				if !errors.Is(err, ErrSessionRejected) {
					t.Fatalf("got %v, want the session rejected", err)
				}
				if !errors.Is(err, ErrDownloadRestricted) {
					t.Fatalf("got %v, want download restricted", err)
				}
				var httpErr *HTTPError
				if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden {
					t.Fatalf("got %v, want HTTP 403 preserved", err)
				}
			}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var asked []string
			client := &Client{token: "token", http: &http.Client{Transport: scriptedRPCs{
				answers: map[string]func() *http.Response{downloadURLRPC: declined, fallbackDownloadURLRPC: tc.fallback},
				asked:   &asked,
			}}}

			signed, err := client.DownloadURL(context.Background(), "KEY", "ALBUM")
			tc.check(t, signed, err)

			want := []string{
				`VrseUb [[["VrseUb","[\"KEY\",null,null,null,\"ALBUM\"]",null,"generic"]]]`,
				`pLFTfd [[["pLFTfd","[[\"KEY\"]]",null,"generic"]]]`,
			}
			if strings.Join(asked, "\n") != strings.Join(want, "\n") {
				t.Fatalf("asked\n%s\nwant\n%s", strings.Join(asked, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// The session is the account's credentials. It goes to the one content host that refuses the
// download without it, and nowhere else — least of all a host chosen by a remote response.
func TestOnlyKnownContentHostsAreFetched(t *testing.T) {
	client := &Client{downloads: &http.Client{}}

	cases := map[string]struct {
		wantSession bool
		wantKnown   bool
	}{
		"https://video-downloads.googleusercontent.com/ADGPM2k":        {false, true},
		"https://photos.fife.usercontent.google.com/pw/AP1Gcz":         {true, true},
		"https://lh3.googleusercontent.com/pw/AP1GczP=d":               {false, false},
		"https://lh3.google.com/pwu/AAYg69Zj":                          {false, false},
		"https://video-downloads.googleusercontent.com.evil.example/x": {false, false},
		"https://photos.fife.usercontent.google.com.evil.example/x":    {false, false},
		"https://evil.example/pw/AP1Gcz":                               {false, false},
	}

	for candidate, want := range cases {
		transport, usesSession, err := client.transportFor(candidate)
		if !want.wantKnown {
			if !errors.Is(err, ErrUnknownContentHost) {
				t.Errorf("%q was accepted, want a refusal", candidate)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q was refused: %v", candidate, err)
			continue
		}
		if carriedSession := transport != anonymousTransport; carriedSession != want.wantSession || usesSession != want.wantSession {
			t.Errorf("%q carried the session = %v (usesSession=%v), want %v", candidate, carriedSession, usesSession, want.wantSession)
		}
	}
}

// cannedResponse answers every request with one prepared reply, which is how the download path
// gets exercised without a network: the only hosts this client will fetch from are Google's, so
// a local test server would be refused before it was ever asked.
type cannedResponse struct{ response *http.Response }

func (c cannedResponse) RoundTrip(*http.Request) (*http.Response, error) { return c.response, nil }

// listeningWriter is the optional upgrade Fetch looks for. What it is told is the only source
// either fact has: the listing carries no filename, and nothing knows how big an item is until
// it has been downloaded.
type listeningWriter struct {
	name  string
	total int64
}

func (w *listeningWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *listeningWriter) Announce(filename string, total int64) {
	w.name, w.total = filename, total
}

func TestFetchTellsTheWriterWhatTheFileIsBeforeTheBytesArrive(t *testing.T) {
	const signedURL = "https://photos.fife.usercontent.google.com/pw/AP1Gcz"

	cases := map[string]struct {
		offset    int64
		status    int
		length    int64
		wantName  string
		wantTotal int64
	}{
		"whole file":                {offset: 0, status: http.StatusOK, length: 40, wantName: "IMG_2044.MOV", wantTotal: 40},
		"resumed after a first try": {offset: 10, status: http.StatusPartialContent, length: 40, wantName: "IMG_2044.MOV", wantTotal: 50},
		// A host that will not say how long the body is leaves no denominator, and a zero says so
		// — the name is still worth having.
		"length withheld": {offset: 0, status: http.StatusOK, length: -1, wantName: "IMG_2044.MOV", wantTotal: 0},
	}

	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			body := strings.Repeat("x", 40)
			header := http.Header{"Content-Disposition": []string{`attachment; filename="IMG_2044.MOV"`}}
			client := &Client{downloads: &http.Client{Transport: cannedResponse{&http.Response{
				StatusCode:    testCase.status,
				Header:        header,
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: testCase.length,
			}}}}

			writer := &listeningWriter{}
			if _, err := client.Fetch(t.Context(), signedURL, testCase.offset, writer); err != nil {
				t.Fatalf("fetching: %v", err)
			}
			if writer.name != testCase.wantName {
				t.Errorf("the writer was told the file is called %q, want %q", writer.name, testCase.wantName)
			}
			if writer.total != testCase.wantTotal {
				t.Errorf("the writer was told the file is %d bytes, want %d", writer.total, testCase.wantTotal)
			}
		})
	}
}

func TestDecodersRejectDriftWithAPath(t *testing.T) {
	cases := map[string]struct {
		payload any
		decode  func(any) error
		want    string
	}{
		"albums is not an array": {
			payload: []any{"not an array", "token"},
			decode:  func(p any) error { _, err := decodeAlbumPage(p); return err },
			want:    "F2A0H[0]",
		},
		"an album lost its id": {
			payload: []any{[]any{[]any{1.0, "title"}}, "token"},
			decode:  func(p any) error { _, err := decodeAlbumPage(p); return err },
			want:    "F2A0H[0][0][6]",
		},
		"items are not an array": {
			payload: []any{nil, "not an array"},
			decode:  func(p any) error { _, err := decodeItemPage(p); return err },
			want:    "snAcKc[1]",
		},
		"an item lost its media key": {
			payload: []any{nil, []any{[]any{nil, nil}}},
			decode:  func(p any) error { _, err := decodeItemPage(p); return err },
			want:    "snAcKc[1][0][0]",
		},
		"an album page cursor is not a string": {
			payload: []any{[]any{}, 42.0},
			decode:  func(p any) error { _, err := decodeAlbumPage(p); return err },
			want:    "F2A0H[1]",
		},
		"a shared album page cursor is not a string": {
			payload: []any{[]any{}, 42.0},
			decode:  func(p any) error { _, err := decodeSharedAlbumPage(p); return err },
			want:    "Z5xsfc[1]",
		},
		"an item page cursor is not a string": {
			payload: []any{nil, []any{}, 42.0},
			decode:  func(p any) error { _, err := decodeItemPage(p); return err },
			want:    "snAcKc[2]",
		},
		"a timeline cursor is not a string": {
			payload: []any{[]any{}, 42.0},
			decode:  func(p any) error { _, err := decodeTimelinePage(p); return err },
			want:    "lcxiM[1]",
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			err := test.decode(test.payload)
			if !errors.Is(err, ErrProtocolDrift) {
				t.Fatalf("got %v, want an ErrProtocolDrift", err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("the drift error does not name %s: %v", test.want, err)
			}
		})
	}
}

// A missing items array is reported the same way whether the album is gone or genuinely drifted,
// so the position on its own does not say which happened. The payload skeleton is what separates
// them, and it is the only thing in the error a maintainer can act on. Every case here lacks the
// album record an empty album's page carries, which is what keeps them drift rather than the
// empty page TestAnEmptyAlbumIsAPageWithNoItemsRatherThanDrift expects.
func TestDriftErrorsCarryThePayloadSkeleton(t *testing.T) {
	cases := map[string]struct {
		payload any
		want    string
	}{
		"no payload at all":       {payload: nil, want: "the payload is null"},
		"an empty envelope":       {payload: []any{}, want: "the payload is []"},
		"an envelope with a hole": {payload: []any{nil}, want: "the payload is [null]"},
		"a page that kept its cursor": {
			payload: []any{nil, nil, "cursor"},
			want:    "the payload is [null,null,str]",
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := decodeItemPage(test.payload)
			if !errors.Is(err, ErrProtocolDrift) {
				t.Fatalf("got %v, want an ErrProtocolDrift", err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("the drift error does not describe the payload as %q: %v", test.want, err)
			}
		})
	}
}

// The shape here was measured from a real empty album on 2026-09-10 — the skeleton
// [null,null,str,[…40],null,num] that 0.1.3's drift report printed — rather than recorded into a
// fixture, so the values are placeholders and the arity is the part that is real.
func TestAnEmptyAlbumIsAPageWithNoItemsRatherThanDrift(t *testing.T) {
	albumRecord := []any{"AF1QipEmptyAlbum", "2025. Karácsonyi kártyaparty"}
	page, err := decodeItemPage([]any{nil, nil, "cursor", albumRecord, nil, 0.0})
	if err != nil {
		t.Fatalf("an empty album did not decode: %v", err)
	}
	if len(page.Items) != 0 {
		t.Errorf("got %d items from an empty album, want none", len(page.Items))
	}
	if page.AlbumTitle != "2025. Karácsonyi kártyaparty" {
		t.Errorf("the empty album lost its title: %q", page.AlbumTitle)
	}
}

// The album record is the whole of the reason an empty page is read as empty. Without it, a page
// that has lost its items has to stay drift: read as an empty album it would tell the syncer that
// every item the album holds has been taken out of it.
func TestAPageWithNeitherItemsNorAnAlbumRecordIsStillDrift(t *testing.T) {
	_, err := decodeItemPage([]any{nil, nil, "cursor", nil, nil, 0.0})
	if !errors.Is(err, ErrProtocolDrift) {
		t.Fatalf("got %v, want an ErrProtocolDrift", err)
	}
}

// The skeleton travels in logs and notifications, so it may report arity and type and nothing
// else. A media key, a signed URL or an album title in a drift report is a leak.
func TestThePayloadSkeletonQuotesNoValues(t *testing.T) {
	payload := []any{
		"AF1Qip371E574DEE0F2D643E2D8F1A357BD630844BC6",
		map[string]any{"76647426": []any{4000.0}},
		"https://photos.fife.usercontent.google.com/scrubbed/7ecf1b4e",
	}

	err := rootOf(payload, albumItemsRPC).at(9).driftf("something absent")
	for _, secret := range []string{"AF1Qip", "76647426", "usercontent", "4000"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the drift error leaks %q: %v", secret, err)
		}
	}
}

// The empty page token is how every caller learns a walk finished, and the syncer reconciles
// an album against that — anything it did not see this pass is recorded as gone from Google.
// So the last page must still decode, and only a genuinely absent cursor may produce the
// token that authorises the deletion.
func TestTheLastPageEndsAWalkAndNothingElseDoes(t *testing.T) {
	decoders := map[string]struct {
		lastPage any
		decode   func(any) (string, error)
	}{
		"albums": {
			lastPage: []any{[]any{}, nil},
			decode:   func(p any) (string, error) { page, err := decodeAlbumPage(p); return page.NextToken, err },
		},
		"shared albums": {
			lastPage: []any{[]any{}, nil},
			decode:   func(p any) (string, error) { page, err := decodeSharedAlbumPage(p); return page.NextToken, err },
		},
		"album items": {
			lastPage: []any{nil, []any{}, nil},
			decode:   func(p any) (string, error) { page, err := decodeItemPage(p); return page.NextToken, err },
		},
		"timeline": {
			lastPage: []any{[]any{}, nil},
			decode:   func(p any) (string, error) { page, err := decodeTimelinePage(p); return page.NextToken, err },
		},
	}

	for name, decoder := range decoders {
		t.Run(name, func(t *testing.T) {
			token, err := decoder.decode(decoder.lastPage)
			if err != nil {
				t.Fatalf("the last page of the %s listing did not decode: %v", name, err)
			}
			if token != "" {
				t.Errorf("the last page of the %s listing carried a token %q", name, token)
			}
		})
	}
}

// A drift report travels into logs and notifications, so it must describe the shape it
// found without echoing media keys, album titles or signed URLs.
func TestDriftErrorsDoNotLeakPayloadContents(t *testing.T) {
	secret := "AF1QipSECRETmediakey"
	_, err := decodeAlbumPage([]any{[]any{[]any{1.0, secret, nil, nil, nil, nil, 42.0}}, "token"})

	if err == nil {
		t.Fatal("a numeric album id was accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("the drift error leaked payload contents: %v", err)
	}
}

func TestDecodeFramesReadsChunkedResponses(t *testing.T) {
	body := ")]}'\n\n38\n[[\"wrb.fr\",\"F2A0H\",\"[[],null]\",null,null,null,\"generic\"]]\n"

	frames, err := decodeFrames(body)
	if err != nil {
		t.Fatalf("decoding a chunked response: %v", err)
	}

	payload, err := payloadFor(frames, "F2A0H")
	if err != nil {
		t.Fatalf("selecting the F2A0H frame: %v", err)
	}
	if _, ok := payload.([]any); !ok {
		t.Fatalf("the payload decoded as %T, want an array", payload)
	}
}

func TestDecodeFramesStepsOverBookkeepingFrames(t *testing.T) {
	body := ")]}'\n\n120\n[[\"wrb.fr\",\"F2A0H\",\"[[],null]\",null,null,null,\"generic\"],[\"di\",51],[\"af.httprm\",51,\"-1234\",7]]\n"

	frames, err := decodeFrames(body)
	if err != nil {
		t.Fatalf("decoding a response with bookkeeping frames: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("decoded %d frames, want all 3 kept", len(frames))
	}
	if _, err := payloadFor(frames, "F2A0H"); err != nil {
		t.Fatalf("the answer was lost among the bookkeeping frames: %v", err)
	}
}

func TestDecodeFramesRejectsAnUnguardedBody(t *testing.T) {
	if _, err := decodeFrames("wat"); !errors.Is(err, ErrProtocolDrift) {
		t.Fatalf("an unguarded body decoded as %v, want drift", err)
	}
}

// Google answers a dead session with its signed-out page, at 200 and with nothing to redirect
// to. Reported as drift it stops the run saying Google changed shape, which is the one message
// that sends the user looking for a bug rather than at the sign-in button.
func TestAnHTMLAnswerIsReadAsASignedOutSessionRatherThanDrift(t *testing.T) {
	for _, body := range []string{
		"<!doctype html><html>sign in</html>",
		"<!DOCTYPE HTML>\n<html lang=\"en\">",
		"\n  <html><body>Sign in - Google Accounts</body></html>",
	} {
		_, err := decodeFrames(body)
		if !errors.Is(err, ErrSessionRejected) {
			t.Errorf("a page answer decoded as %v, want a rejected session", err)
		}
		if errors.Is(err, ErrProtocolDrift) {
			t.Errorf("a page answer was also reported as drift: %v", err)
		}
	}
}

func TestPayloadForNamesTheFramesItSaw(t *testing.T) {
	frames := []frame{{tag: "wrb.fr", rpcID: "snAcKc", payload: "[]"}}

	_, err := payloadFor(frames, "F2A0H")
	if !errors.Is(err, ErrProtocolDrift) {
		t.Fatalf("got %v, want drift", err)
	}
	if !strings.Contains(err.Error(), "snAcKc") {
		t.Errorf("the error does not say which frames arrived: %v", err)
	}
}

// Content-Disposition is remote input that becomes a filesystem path.
func TestSanitizeFilenameStripsPathTraversal(t *testing.T) {
	cases := map[string]string{
		"IMG_2041.HEIC":             "IMG_2041.HEIC",
		"../../../etc/passwd":       "passwd",
		"/absolute/path/photo.jpg":  "photo.jpg",
		`..\..\windows\system32.db`: "system32.db",
		"":                          "",
		"..":                        "",
		"/":                         "",
	}

	for input, want := range cases {
		if got := sanitizeFilename(input); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestHTTPErrorRetryPolicy(t *testing.T) {
	cases := map[int]bool{
		429: true, 500: true, 503: true,
		400: false, 404: false, 418: false,
	}

	for status, want := range cases {
		if got := (&HTTPError{StatusCode: status}).Retryable(); got != want {
			t.Errorf("HTTP %d retryable = %v, want %v", status, got, want)
		}
	}
}

// A signed URL is a credential for the file it names, and a failed download's error is logged
// and kept on the item. net/http writes the whole URL into its errors, so this checks that none
// of it survives past the host — while the cause stays matchable for the retry decisions.
func TestAFailedDownloadDoesNotRepeatItsSignedURL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client := &Client{}
	_, err := client.Fetch(ctx, "https://video-downloads.googleusercontent.com/SIGNATURE-abc123?sig=SECRET", 0, io.Discard)
	if err == nil {
		t.Fatal("a cancelled download succeeded")
	}
	if strings.Contains(err.Error(), "SIGNATURE") || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("the error repeats the signed URL: %v", err)
	}
	if !strings.Contains(err.Error(), "video-downloads.googleusercontent.com") {
		t.Errorf("the error no longer names the host it failed at: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the cause is no longer matchable: %v", err)
	}
}

func TestStatusErrorsPreserveHTTPErrorAndRetryAfter(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusGone} {
		resp := &http.Response{
			StatusCode: code,
			Header:     http.Header{"Retry-After": []string{"3600"}},
		}
		err := contentStatusError(resp)
		if !errors.Is(err, ErrSignedURLRejected) {
			t.Errorf("contentStatusError(%d) = %v, want ErrSignedURLRejected", code, err)
		}
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != code || httpErr.RetryAfter != time.Hour {
			t.Errorf("contentStatusError(%d) = %v, want HTTPError{StatusCode:%d, RetryAfter:1h}", code, err, code)
		}
	}

	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		resp := &http.Response{
			StatusCode: code,
			Header:     http.Header{"Retry-After": []string{"120"}},
		}
		err := statusError(resp)
		if !errors.Is(err, ErrSessionRejected) {
			t.Errorf("statusError(%d) = %v, want ErrSessionRejected", code, err)
		}
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != code || httpErr.RetryAfter != 2*time.Minute {
			t.Errorf("statusError(%d) = %v, want HTTPError{StatusCode:%d, RetryAfter:2m}", code, err, code)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type recordingWriter struct {
	announced bool
	buf       strings.Builder
}

func (w *recordingWriter) Announce(string, int64) { w.announced = true }

func (w *recordingWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func TestFetchRejectsSignInRedirectAndHTMLWithoutWritingOrAnnouncing(t *testing.T) {
	prev := anonymousTransport
	t.Cleanup(func() { anonymousTransport = prev })

	const anonymousURL = "https://video-downloads.googleusercontent.com/video-key?sig=SUPERSECRET"
	const sessionURL = "https://photos.fife.usercontent.google.com/photo-key?sig=SUPERSECRET"

	cases := map[string]struct {
		target  string
		offset  int64
		resp    func(*http.Request) *http.Response
		wantErr error
	}{
		"anonymous host redirect to sign in": {
			target: anonymousURL,
			resp: func(r *http.Request) *http.Response {
				finalReq := r.Clone(r.Context())
				finalReq.URL, _ = url.Parse("https://accounts.google.com/ServiceLogin")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"video/mp4"}},
					Body:       io.NopCloser(strings.NewReader("not a video")),
					Request:    finalReq,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
		"session host redirect to sign in": {
			target: sessionURL,
			resp: func(r *http.Request) *http.Response {
				finalReq := r.Clone(r.Context())
				finalReq.URL, _ = url.Parse("https://accounts.google.com/ServiceLogin")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
					Body:       io.NopCloser(strings.NewReader("not a photo")),
					Request:    finalReq,
				}
			},
			wantErr: ErrSessionRejected,
		},
		"text/html header": {
			target: anonymousURL,
			resp: func(r *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("<html>quota exceeded</html>")),
					Request:    r,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
		"application/xhtml+xml header": {
			target: anonymousURL,
			resp: func(r *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/xhtml+xml"}},
					Body:       io.NopCloser(strings.NewReader("<html>blocked</html>")),
					Request:    r,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
		"sniffed HTML body with octet-stream header": {
			target: anonymousURL,
			resp: func(r *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
					Body:       io.NopCloser(strings.NewReader("\n  <!DOCTYPE html><html><body>Too many downloads</body></html>")),
					Request:    r,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
		"resumed request answered with 200 text/html does not become ErrRangeIgnored": {
			target: anonymousURL,
			offset: 1024,
			resp: func(r *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("<html>restricted</html>")),
					Request:    r,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
		"resumed request answered with 200 sniffed HTML does not become ErrRangeIgnored": {
			target: anonymousURL,
			offset: 1024,
			resp: func(r *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
					Body:       io.NopCloser(strings.NewReader("<!doctype html><html>restricted</html>")),
					Request:    r,
				}
			},
			wantErr: ErrUnexpectedHTML,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			transport := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return tc.resp(r), nil
			})}
			anonymousTransport = transport
			client := &Client{downloads: transport}

			var writer recordingWriter
			_, err := client.Fetch(context.Background(), tc.target, tc.offset, &writer)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Fetch returned %v, want %v", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "SUPERSECRET") || strings.Contains(err.Error(), "video-key") || strings.Contains(err.Error(), "photo-key") {
				t.Errorf("Fetch error leaked signed URL: %v", err)
			}
			if writer.announced {
				t.Error("Fetch called Announce before rejecting the response")
			}
			if writer.buf.Len() != 0 {
				t.Errorf("Fetch wrote %d bytes before rejecting the response", writer.buf.Len())
			}
		})
	}
}

func TestFetchPreservesPeekedBytesForValidMedia(t *testing.T) {
	prev := anonymousTransport
	t.Cleanup(func() { anonymousTransport = prev })

	payload := strings.Repeat("0123456789abcdef", 64)
	anonymousTransport = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: int64(len(payload)),
			Header:        http.Header{"Content-Type": []string{"video/mp4"}},
			Body:          io.NopCloser(strings.NewReader(payload)),
			Request:       r,
		}, nil
	})}

	var writer recordingWriter
	dl, err := (&Client{}).Fetch(context.Background(), "https://video-downloads.googleusercontent.com/ok", 0, &writer)
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if !writer.announced {
		t.Error("Fetch did not call Announce for a valid video")
	}
	if dl.Size != int64(len(payload)) || writer.buf.String() != payload {
		t.Errorf("got size %d (len %d), want %d exact bytes", dl.Size, writer.buf.Len(), len(payload))
	}
}

func TestBatchDownloadURLCallsPLFTfdWithAllKeys(t *testing.T) {
	signedURL := "https://video-downloads.googleusercontent.com/BATCH_ZIP"
	var asked []string
	var sourcePaths []string

	client := &Client{token: "token", http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		asked = append(asked, r.URL.Query().Get("rpcids")+" "+form.Get("f.req"))
		sourcePaths = append(sourcePaths, r.URL.Query().Get("source-path"))
		resp := batchexecuteAnswer(fallbackDownloadURLRPC, `["`+signedURL+`"]`)()
		resp.Request = r
		return resp, nil
	})}}

	got, err := client.BatchDownloadURL(context.Background(), []string{"K1", "K2", "K3"}, "")
	if err != nil || got != signedURL {
		t.Fatalf("BatchDownloadURL = %q, %v; want %q", got, err, signedURL)
	}
	wantReq := `pLFTfd [[["pLFTfd","[[\"K1\",\"K2\",\"K3\"]]",null,"generic"]]]`
	if len(asked) != 1 || asked[0] != wantReq {
		t.Errorf("asked %v, want [%s]", asked, wantReq)
	}
	if len(sourcePaths) != 1 || sourcePaths[0] != "/" {
		t.Errorf("source-path = %v, want [/]", sourcePaths)
	}

	if _, err := client.BatchDownloadURL(context.Background(), []string{"K1", "K2"}, "ALB1"); err != nil {
		t.Fatalf("BatchDownloadURL with album failed: %v", err)
	}
	if sourcePaths[1] != "/album/ALB1" {
		t.Errorf("source-path with album = %q, want /album/ALB1", sourcePaths[1])
	}

	if _, err := client.BatchDownloadURL(context.Background(), nil, ""); err == nil {
		t.Error("BatchDownloadURL accepted an empty key slice")
	}
}

func TestFetchReportsContentLengthAndAcceptRanges(t *testing.T) {
	prev := anonymousTransport
	t.Cleanup(func() { anonymousTransport = prev })

	payload := "zip-bytes"
	anonymousTransport = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: -1,
			Header: http.Header{
				"Content-Type":        []string{"application/zip"},
				"Accept-Ranges":       []string{"none"},
				"Content-Disposition": []string{`attachment; filename="Photos.zip"`},
			},
			Body:    io.NopCloser(strings.NewReader(payload)),
			Request: r,
		}, nil
	})}

	var writer recordingWriter
	dl, err := (&Client{}).Fetch(context.Background(), "https://video-downloads.googleusercontent.com/zip", 0, &writer)
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if dl.ContentLength != -1 {
		t.Errorf("ContentLength = %d, want -1 for chunked response", dl.ContentLength)
	}
	if dl.AcceptRanges != "none" {
		t.Errorf("AcceptRanges = %q, want none", dl.AcceptRanges)
	}
	if dl.Filename != "Photos.zip" || dl.Size != int64(len(payload)) {
		t.Errorf("unexpected download metadata: %+v", dl)
	}
}

func TestDownloadBatchStreamsZipAndRedactsSignedURLOnError(t *testing.T) {
	prev := anonymousTransport
	t.Cleanup(func() { anonymousTransport = prev })

	const signedURL = "https://video-downloads.googleusercontent.com/BATCH_TOKEN?sig=TOPSECRET"
	zipPayload := "PK\x03\x04batch-zip-bytes"

	var asked string
	var sourcePath string
	var gotHost string
	client := &Client{token: "token", http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		asked = r.URL.Query().Get("rpcids") + " " + form.Get("f.req")
		sourcePath = r.URL.Query().Get("source-path")
		resp := batchexecuteAnswer(fallbackDownloadURLRPC, `["`+signedURL+`"]`)()
		resp.Request = r
		return resp, nil
	})}}

	anonymousTransport = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotHost = r.URL.Host
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: -1,
			Header: http.Header{
				"Content-Type":        []string{"application/zip"},
				"Accept-Ranges":       []string{"none"},
				"Content-Disposition": []string{`attachment; filename="Photos.zip"`},
			},
			Body:    io.NopCloser(strings.NewReader(zipPayload)),
			Request: r,
		}, nil
	})}

	var writer recordingWriter
	dl, err := client.DownloadBatch(context.Background(), []string{"K1", "K2"}, &writer)
	if err != nil {
		t.Fatalf("DownloadBatch failed: %v", err)
	}
	wantReq := `pLFTfd [[["pLFTfd","[[\"K1\",\"K2\"]]",null,"generic"]]]`
	if asked != wantReq || sourcePath != "/" {
		t.Errorf("got RPC %q source-path %q, want %q and /", asked, sourcePath, wantReq)
	}
	if gotHost != "video-downloads.googleusercontent.com" {
		t.Errorf("fetched from host %q, want video-downloads.googleusercontent.com", gotHost)
	}
	if dl.Filename != "Photos.zip" || dl.ContentLength != -1 || dl.AcceptRanges != "none" || writer.buf.String() != zipPayload {
		t.Errorf("unexpected download result %+v body=%q", dl, writer.buf.String())
	}

	// Transport failure during Fetch must redact the signed URL while preserving the host.
	// net/http.Client.Do wraps the RoundTrip error in *url.Error carrying the full signed URL.
	anonymousTransport = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})}
	_, err = client.DownloadBatch(context.Background(), []string{"K1", "K2"}, io.Discard)
	if err == nil {
		t.Fatal("expected DownloadBatch to fail on transport error")
	}
	if strings.Contains(err.Error(), "BATCH_TOKEN") || strings.Contains(err.Error(), "TOPSECRET") {
		t.Errorf("DownloadBatch error leaked signed URL: %v", err)
	}
	if !strings.Contains(err.Error(), "video-downloads.googleusercontent.com") {
		t.Errorf("DownloadBatch error omitted host: %v", err)
	}
}
