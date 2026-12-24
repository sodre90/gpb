package gphotos

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// servingThumbnails stands a server in for Google's image host and lets the client send it the
// cookies, which the allowlist would otherwise refuse.
func servingThumbnails(t *testing.T, handler http.HandlerFunc) (*Client, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)

	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parsing the test server's address: %v", err)
	}
	thumbnailHosts[address.Host] = true
	t.Cleanup(func() { delete(thumbnailHosts, address.Host) })

	return &Client{downloads: server.Client()}, server.URL + "/pw/item"
}

func TestARenditionIsAskedForAtTheEdgeGivenAndTheGridStaysAt256(t *testing.T) {
	var asked []string
	client, baseURL := servingThumbnails(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		w.Write([]byte("picture"))
	})

	var rendition, thumbnail bytes.Buffer
	if _, err := client.Rendition(t.Context(), baseURL, 1440, &rendition); err != nil {
		t.Fatalf("rendition: %v", err)
	}
	if _, err := client.Thumbnail(t.Context(), baseURL, &thumbnail); err != nil {
		t.Fatalf("thumbnail: %v", err)
	}

	want := []string{"/pw/item=w1440-h1440", "/pw/item=w256-h256"}
	if len(asked) != 2 || asked[0] != want[0] || asked[1] != want[1] {
		t.Errorf("asked for %q, want %q", asked, want)
	}
	if rendition.String() != "picture" {
		t.Errorf("streamed %q", rendition.String())
	}
}

func TestARenditionThatIsGoneSaysSo(t *testing.T) {
	client, baseURL := servingThumbnails(t, http.NotFound)

	_, err := client.Rendition(t.Context(), baseURL, 1440, &bytes.Buffer{})

	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Errorf("a missing picture gave %v, want HTTP 404", err)
	}
}
