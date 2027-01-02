package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gpb/internal/store"
	"gpb/internal/vault"
)

func apiLoginToken(t *testing.T, handler http.Handler) string {
	t.Helper()
	rec := apiJSON(handler, http.MethodPost, "/api/v1/login", "", map[string]string{"password": testPassword})
	if rec.Code != http.StatusOK {
		t.Fatalf("API login returned %d: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Token == "" {
		t.Fatalf("reading the API login response: %v (%s)", err, rec.Body.String())
	}
	return response.Token
}

func initWebVaultForTest(t *testing.T, server *Server, handler http.Handler, cookie *http.Cookie) *vault.Session {
	t.Helper()
	rec := localPostForm(handler, "/vault/init", url.Values{
		"passphrase": {testVaultPass},
		"confirm":    {testVaultPass},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("vault init returned %d: %s", rec.Code, rec.Body.String())
	}
	sess, _, _, ok := server.vaultSessions.get(cookie.Value, 15*time.Minute)
	if !ok {
		t.Fatal("expected an unlocked vault session")
	}
	return sess
}

func initAPIVaultForTest(t *testing.T, server *Server, handler http.Handler, token string) *vault.Session {
	t.Helper()
	rec := apiJSON(handler, http.MethodPost, "/api/v1/vault/init", token, map[string]string{
		"passphrase": testVaultPass,
		"confirm":    testVaultPass,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("API vault init returned %d: %s", rec.Code, rec.Body.String())
	}
	sess, _, _, ok := server.vaultSessions.get(token, 15*time.Minute)
	if !ok {
		t.Fatal("expected an unlocked API vault session")
	}
	return sess
}

func addVaultMediaForTest(t *testing.T, sess *vault.Session, filename, mime, kind string, albumIDs, tags []string) vault.Entry {
	t.Helper()
	entry, err := sess.Add(context.Background(), bytes.NewReader([]byte(filename+"-bytes")), vault.BlobMeta{
		Filename: filename, MIME: mime, Kind: kind, AlbumIDs: albumIDs, Tags: tags,
	}, nil)
	if err != nil {
		t.Fatalf("adding %s to the vault: %v", filename, err)
	}
	return entry
}

func localSaveInPlace(handler http.Handler, path string, values url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.RemoteAddr = "127.0.0.1:43210"
	if cookie != nil {
		request.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	return rec
}

func TestAlbumItemStarPostsAndRedirectsPreservingFilters(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday 2026", ItemCount: 3})
	keys := seedItems(t, server, "holiday", 3)
	cookie := login(t, handler)

	rec := postForm(handler, "/album/holiday/item/"+keys[0]+"/favourite", url.Values{
		"favourite":  {"yes"},
		"page":       {"2"},
		"favourites": {"only"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("starring an item returned %d, want 303", rec.Code)
	}
	location := rec.Header().Get("Location")
	if !strings.Contains(location, "page=2") || !strings.Contains(location, "favourites=only") {
		t.Errorf("the redirect went to %q, which drops the page or the filter", location)
	}
	item, err := server.store.Item(keys[0])
	if err != nil {
		t.Fatalf("reading the starred item: %v", err)
	}
	if !item.Favourite {
		t.Fatal("posting the star did not record it")
	}

	inPlace := saveInPlace(handler, "/album/holiday/item/"+keys[2]+"/favourite", url.Values{"favourite": {"yes"}}, cookie)
	if inPlace.Code != http.StatusOK {
		t.Fatalf("in-place starring returned %d: %s", inPlace.Code, inPlace.Body.String())
	}
	var answer struct {
		Favourite bool `json:"favourite"`
	}
	if err := json.Unmarshal(inPlace.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decoding the in-place answer: %v (%s)", err, inPlace.Body.String())
	}
	if !answer.Favourite {
		t.Errorf("in-place starring answered %+v", answer)
	}
	second, err := server.store.Item(keys[2])
	if err != nil {
		t.Fatalf("reading the second starred item: %v", err)
	}
	if !second.Favourite {
		t.Fatal("in-place starring did not record it")
	}

	unstar := saveInPlace(handler, "/album/holiday/item/"+keys[0]+"/favourite", url.Values{"favourite": {"no"}}, cookie)
	if unstar.Code != http.StatusOK {
		t.Fatalf("in-place unstarring returned %d: %s", unstar.Code, unstar.Body.String())
	}
	answer = struct {
		Favourite bool `json:"favourite"`
	}{}
	if err := json.Unmarshal(unstar.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decoding the unstar answer: %v", err)
	}
	if answer.Favourite {
		t.Errorf("in-place unstarring answered %+v", answer)
	}
	first, err := server.store.Item(keys[0])
	if err != nil {
		t.Fatalf("reading the unstarred item: %v", err)
	}
	if first.Favourite {
		t.Fatal("in-place unstarring did not clear the star")
	}
}

func TestAlbumFavouritesFilterGridCellsAndPager(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday 2026", ItemCount: 3})
	keys := seedItems(t, server, "holiday", 3)
	for _, key := range []string{keys[0], keys[2]} {
		if err := server.store.SetItemFavourite(key, true); err != nil {
			t.Fatalf("starring %s: %v", key, err)
		}
	}
	cookie := login(t, handler)

	body := get(handler, "/album/holiday?favourites=only", cookie).Body.String()
	for _, want := range []string{
		"/thumb/" + keys[0],
		"/thumb/" + keys[2],
		`data-cells="/album/holiday/cells?favourites=only"`,
		`class="grid-star"`,
		`formaction="/album/holiday/item/` + keys[0] + `/favourite"`,
		`aria-pressed="true"`,
		`name="favourites" value="only"`,
		`aria-current="true"`,
		"★ Favourites",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the filtered album page is missing %q", want)
		}
	}
	if strings.Contains(body, "/thumb/"+keys[1]) {
		t.Error("the filtered album page showed an unstarred item")
	}

	cells := get(handler, "/album/holiday/cells?favourites=only&offset=0&limit=10", cookie).Body.String()
	if !strings.Contains(cells, "/thumb/"+keys[0]) || !strings.Contains(cells, "/thumb/"+keys[2]) {
		t.Error("the filtered cells window is missing a starred item")
	}
	if strings.Contains(cells, "/thumb/"+keys[1]) {
		t.Error("the filtered cells window showed an unstarred item")
	}
	if !strings.Contains(cells, `class="grid-star"`) {
		t.Error("the filtered cells window has no star")
	}

	unfiltered := get(handler, "/album/holiday/cells?offset=0&limit=10", cookie).Body.String()
	for _, key := range keys {
		if !strings.Contains(unfiltered, "/thumb/"+key) {
			t.Errorf("the unfiltered cells window is missing %s", key)
		}
	}
	if !strings.Contains(unfiltered, `formaction="/album/holiday/item/`+keys[1]+`/favourite"`) {
		t.Error("an unstarred album cell has no star form")
	}
	if strings.Contains(unfiltered, `data-cells="/album/holiday/cells?favourites=only"`) {
		t.Error("the unfiltered page claims to be filtered")
	}
}

func TestAlbumFavouritesFilterPagerAndEmptyState(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday 2026", ItemCount: pageSize + 1})
	keys := seedItems(t, server, "holiday", pageSize+1)
	for _, key := range keys {
		if err := server.store.SetItemFavourite(key, true); err != nil {
			t.Fatalf("starring %s: %v", key, err)
		}
	}
	cookie := login(t, handler)

	first := get(handler, "/album/holiday?favourites=only", cookie).Body.String()
	if !strings.Contains(first, `href="/album/holiday?page=2&favourites=only"`) {
		t.Errorf("the forward pager link drops the favourites filter:\n%s", pagerLinks(first))
	}
	second := get(handler, "/album/holiday?favourites=only&page=2", cookie).Body.String()
	if !strings.Contains(second, `href="/album/holiday?page=1&favourites=only"`) {
		t.Errorf("the back pager link drops the favourites filter:\n%s", pagerLinks(second))
	}

	seedAlbums(t, server, store.Album{ID: "quiet", Title: "Quiet", ItemCount: 2})
	for index := range 2 {
		key := fmt.Sprintf("QUIET%04d", index)
		if err := server.store.UpsertItem(store.MediaItem{
			MediaKey: key, Filename: key + ".jpg", CapturedAt: time.Now(),
		}, time.Now()); err != nil {
			t.Fatalf("seeding quiet item: %v", err)
		}
		if err := server.store.LinkItemToAlbum("quiet", key); err != nil {
			t.Fatalf("linking quiet item: %v", err)
		}
	}
	empty := get(handler, "/album/quiet?favourites=only", cookie).Body.String()
	if !strings.Contains(empty, "No favourites in this album yet.") {
		t.Error("an empty filtered album does not say it has no favourites")
	}
	if !strings.Contains(empty, `href="/album/quiet"`) {
		t.Error("an empty filtered album offers no way back to all items")
	}
	if strings.Contains(empty, "Nothing listed for this album yet.") {
		t.Error("an empty filtered album claims it has never been listed")
	}
	if calls := runsOf(server).calls(); len(calls) != 0 {
		t.Errorf("an already-walked album with no favourites started a listing: %v", calls)
	}
}

func pagerLinks(body string) string {
	var links []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "page=") {
			links = append(links, strings.TrimSpace(line))
		}
	}
	return strings.Join(links, "\n")
}

func TestLocalAlbumItemCanBeStarred(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	local, err := server.store.CreateLocalAlbum("Local", time.Now())
	if err != nil {
		t.Fatalf("creating a local album: %v", err)
	}
	if err := server.store.InsertLocalItem(store.MediaItem{
		MediaKey: "local:item1", Filename: "local.jpg", LocalPath: "/tmp/local.jpg",
	}, local.ID, time.Now()); err != nil {
		t.Fatalf("inserting a local item: %v", err)
	}

	before := get(handler, "/album/"+local.ID+"?favourites=only", cookie).Body.String()
	if !strings.Contains(before, "No favourites in this album yet.") {
		t.Error("an empty filtered local album does not say it has no favourites")
	}

	rec := postForm(handler, "/album/"+local.ID+"/item/local:item1/favourite",
		url.Values{"favourite": {"yes"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("starring a local item returned %d, want 303", rec.Code)
	}
	after := get(handler, "/album/"+local.ID+"?favourites=only", cookie).Body.String()
	if !strings.Contains(after, "/thumb/local:item1") {
		t.Error("the filtered local album does not show the starred item")
	}
	if !strings.Contains(after, `formaction="/album/`+local.ID+`/item/local:item1/favourite"`) {
		t.Error("the local album cell has no star form")
	}
}

func TestAPIItemFavouritePatchAndFilteredAlbumItems(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday 2026", ItemCount: 3})
	keys := seedItems(t, server, "holiday", 3)
	token := apiLoginToken(t, handler)

	patch := apiJSON(handler, http.MethodPatch, "/api/v1/items/"+keys[0], token, map[string]bool{"favourite": true})
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/items/%s returned %d: %s", keys[0], patch.Code, patch.Body.String())
	}
	var patched apiItem
	if err := json.Unmarshal(patch.Body.Bytes(), &patched); err != nil {
		t.Fatalf("decoding the patched item: %v", err)
	}
	if !patched.Favourite || patched.MediaKey != keys[0] {
		t.Errorf("PATCH answered %+v", patched)
	}
	stored, err := server.store.Item(keys[0])
	if err != nil {
		t.Fatalf("reading the patched item: %v", err)
	}
	if !stored.Favourite {
		t.Fatal("the PATCH did not record the star")
	}

	if rec := apiJSON(handler, http.MethodPatch, "/api/v1/items/"+keys[0], token, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Errorf("PATCH without favourite returned %d, want 400", rec.Code)
	}
	if rec := apiJSON(handler, http.MethodPatch, "/api/v1/items/does-not-exist", token, map[string]bool{"favourite": true}); rec.Code != http.StatusNotFound {
		t.Errorf("PATCH on an unknown item returned %d, want 404", rec.Code)
	}

	var list struct {
		Items   []apiItem `json:"items"`
		Total   int       `json:"total"`
		HasMore bool      `json:"has_more"`
	}
	filtered := apiJSON(handler, http.MethodGet, "/api/v1/albums/holiday/items?favourites=only", token, nil)
	if filtered.Code != http.StatusOK {
		t.Fatalf("filtered album items returned %d: %s", filtered.Code, filtered.Body.String())
	}
	if err := json.Unmarshal(filtered.Body.Bytes(), &list); err != nil {
		t.Fatalf("decoding the filtered album items: %v", err)
	}
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].MediaKey != keys[0] || !list.Items[0].Favourite || list.HasMore {
		t.Errorf("the filtered album items are %+v", list)
	}

	var all struct {
		Total int `json:"total"`
	}
	unfiltered := apiJSON(handler, http.MethodGet, "/api/v1/albums/holiday/items", token, nil)
	if err := json.Unmarshal(unfiltered.Body.Bytes(), &all); err != nil {
		t.Fatalf("decoding the unfiltered album items: %v", err)
	}
	if all.Total != 3 {
		t.Errorf("the unfiltered album total is %d, want 3", all.Total)
	}

	unstar := apiJSON(handler, http.MethodPatch, "/api/v1/items/"+keys[0], token, map[string]bool{"favourite": false})
	if unstar.Code != http.StatusOK {
		t.Fatalf("unstarring via API returned %d: %s", unstar.Code, unstar.Body.String())
	}
	empty := apiJSON(handler, http.MethodGet, "/api/v1/albums/holiday/items?favourites=only", token, nil)
	if err := json.Unmarshal(empty.Body.Bytes(), &list); err != nil {
		t.Fatalf("decoding the emptied filter: %v", err)
	}
	if list.Total != 0 || len(list.Items) != 0 {
		t.Errorf("the filter still shows %+v after unstarring", list)
	}
}

func TestVaultItemFavouriteFormAndFilteredViews(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	cookie := login(t, handler)
	sess := initWebVaultForTest(t, server, handler, cookie)

	album, err := sess.CreateAlbum("Summer")
	if err != nil {
		t.Fatalf("creating album: %v", err)
	}
	emptyAlbum, err := sess.CreateAlbum("Empty")
	if err != nil {
		t.Fatalf("creating empty album: %v", err)
	}
	favPhoto := addVaultMediaForTest(t, sess, "beach.jpg", "image/jpeg", vault.KindPhoto, []string{album.ID}, []string{"summer"})
	addVaultMediaForTest(t, sess, "mountain.jpg", "image/jpeg", vault.KindPhoto, []string{album.ID}, []string{"summer"})
	favVideo := addVaultMediaForTest(t, sess, "clip.mp4", "video/mp4", vault.KindVideo, nil, nil)
	extra := addVaultMediaForTest(t, sess, "extra.jpg", "image/jpeg", vault.KindPhoto, nil, nil)

	redirect := localPostForm(handler, "/vault/item/"+favPhoto.ID+"/favourite", url.Values{
		"favourite":         {"yes"},
		"return_album":      {album.ID},
		"return_kind":       {"photo"},
		"return_q":          {"beach"},
		"return_tag":        {"summer"},
		"return_favourites": {"only"},
	}, cookie)
	if redirect.Code != http.StatusSeeOther {
		t.Fatalf("starring a vault item returned %d, want 303", redirect.Code)
	}
	location := redirect.Header().Get("Location")
	if strings.Contains(location, "Summer") {
		t.Errorf("the vault redirect leaked the album name: %q", location)
	}
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parsing the vault redirect %q: %v", location, err)
	}
	query := parsed.Query()
	if query.Get("album") != album.ID || query.Get("kind") != "photo" || query.Get("q") != "beach" ||
		query.Get("tag") != "summer" || query.Get("favourites") != "only" {
		t.Errorf("the vault redirect dropped a filter: %q", location)
	}
	starred, err := sess.Get(favPhoto.ID)
	if err != nil {
		t.Fatalf("reading the starred vault item: %v", err)
	}
	if !starred.Favourite {
		t.Fatal("posting the vault star did not record it")
	}

	inPlace := localSaveInPlace(handler, "/vault/item/"+favVideo.ID+"/favourite",
		url.Values{"favourite": {"yes"}}, cookie)
	if inPlace.Code != http.StatusOK {
		t.Fatalf("in-place vault starring returned %d: %s", inPlace.Code, inPlace.Body.String())
	}
	var answer struct {
		Favourite bool `json:"favourite"`
	}
	if err := json.Unmarshal(inPlace.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decoding the in-place vault answer: %v (%s)", err, inPlace.Body.String())
	}
	if !answer.Favourite {
		t.Errorf("in-place vault starring answered %+v", answer)
	}
	video, err := sess.Get(favVideo.ID)
	if err != nil {
		t.Fatalf("reading the starred vault video: %v", err)
	}
	if !video.Favourite {
		t.Fatal("in-place vault starring did not record it")
	}

	body := localGet(handler, "/vault?favourites=only", cookie).Body.String()
	for _, want := range []string{
		"beach.jpg",
		"clip.mp4",
		"★ Favourites",
		`aria-current="true">★ Favourites`,
		`href="/vault?kind=photo&favourites=only"`,
		`name="favourites" value="only"`,
		`class="small">Clear`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the filtered vault page is missing %q", want)
		}
	}
	for _, unwanted := range []string{"mountain.jpg", "extra.jpg"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("the filtered vault page showed the unstarred %s", unwanted)
		}
	}

	cells := localGet(handler, "/vault/cells?favourites=only&offset=0&limit=200", cookie).Body.String()
	for _, want := range []string{
		"beach.jpg",
		"clip.mp4",
		`data-vault-star`,
		`name="return_favourites" value="only"`,
		`aria-pressed="true"`,
		`action="/vault/item/` + favPhoto.ID + `/favourite"`,
	} {
		if !strings.Contains(cells, want) {
			t.Errorf("the filtered vault cells are missing %q", want)
		}
	}
	if strings.Contains(cells, "mountain.jpg") {
		t.Error("the filtered vault cells showed an unstarred item")
	}

	albumView := localGet(handler, "/vault?album="+url.QueryEscape(album.ID)+"&favourites=only", cookie).Body.String()
	if !strings.Contains(albumView, "beach.jpg") || strings.Contains(albumView, "mountain.jpg") {
		t.Error("the filtered vault album did not narrow to its starred item")
	}
	if !strings.Contains(albumView, `name="return_album" value="`+album.ID+`"`) {
		t.Error("a vault cell inside an album does not carry its album back to the star redirect")
	}
	if strings.Contains(albumView, "clip.mp4") {
		t.Error("the filtered vault album showed an item outside it")
	}

	empty := localGet(handler, "/vault?album="+url.QueryEscape(emptyAlbum.ID)+"&favourites=only", cookie).Body.String()
	if !strings.Contains(empty, "No favourites match this view yet.") {
		t.Error("an empty filtered vault album does not say it has no favourites")
	}
	if !strings.Contains(empty, "★ Favourites") {
		t.Error("the vault toolbar disappeared when the filtered album was empty")
	}

	// A return_album naming something else must not become an open redirect.
	open := localPostForm(handler, "/vault/item/"+extra.ID+"/favourite", url.Values{
		"favourite":    {"yes"},
		"return_album": {"https://evil.example/"},
	}, cookie)
	if open.Code != http.StatusSeeOther {
		t.Fatalf("starring with an invalid return album returned %d", open.Code)
	}
	openURL, err := url.Parse(open.Header().Get("Location"))
	if err != nil || openURL.Host != "" || openURL.Query().Get("album") != "" {
		t.Errorf("the invalid return album produced the redirect %q", open.Header().Get("Location"))
	}
}

func TestAPIVaultItemFavouriteAndFilter(t *testing.T) {
	server, _ := newVaultTestServer(t)
	handler := server.Handler()
	token := apiLoginToken(t, handler)
	sess := initAPIVaultForTest(t, server, handler, token)

	first := addVaultMediaForTest(t, sess, "one.jpg", "image/jpeg", vault.KindPhoto, nil, nil)
	addVaultMediaForTest(t, sess, "two.jpg", "image/jpeg", vault.KindPhoto, nil, nil)

	patch := apiJSON(handler, http.MethodPatch, "/api/v1/vault/items/"+first.ID, token, map[string]bool{"favourite": true})
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH vault favourite returned %d: %s", patch.Code, patch.Body.String())
	}
	var patched apiVaultItem
	if err := json.Unmarshal(patch.Body.Bytes(), &patched); err != nil {
		t.Fatalf("decoding the patched vault item: %v", err)
	}
	if !patched.Favourite || patched.ID != first.ID {
		t.Errorf("PATCH vault favourite answered %+v", patched)
	}

	notes := apiJSON(handler, http.MethodPatch, "/api/v1/vault/items/"+first.ID, token, map[string]string{"notes": "kept"})
	if notes.Code != http.StatusOK {
		t.Fatalf("PATCH vault notes returned %d: %s", notes.Code, notes.Body.String())
	}
	var noted apiVaultItem
	if err := json.Unmarshal(notes.Body.Bytes(), &noted); err != nil {
		t.Fatalf("decoding the noted vault item: %v", err)
	}
	if !noted.Favourite || noted.Notes != "kept" {
		t.Errorf("updating notes lost the star: %+v", noted)
	}

	var list struct {
		Items []apiVaultItem `json:"items"`
	}
	filtered := apiJSON(handler, http.MethodGet, "/api/v1/vault/items?favourites=only", token, nil)
	if filtered.Code != http.StatusOK {
		t.Fatalf("filtered vault items returned %d: %s", filtered.Code, filtered.Body.String())
	}
	if err := json.Unmarshal(filtered.Body.Bytes(), &list); err != nil {
		t.Fatalf("decoding the filtered vault items: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != first.ID || !list.Items[0].Favourite {
		t.Errorf("the filtered vault items are %+v, want only %s", list.Items, first.ID)
	}

	unstar := apiJSON(handler, http.MethodPatch, "/api/v1/vault/items/"+first.ID, token, map[string]bool{"favourite": false})
	if unstar.Code != http.StatusOK {
		t.Fatalf("unstarring a vault item returned %d: %s", unstar.Code, unstar.Body.String())
	}
	empty := apiJSON(handler, http.MethodGet, "/api/v1/vault/items?favourites=only", token, nil)
	if err := json.Unmarshal(empty.Body.Bytes(), &list); err != nil {
		t.Fatalf("decoding the emptied vault filter: %v", err)
	}
	if len(list.Items) != 0 {
		t.Errorf("the vault filter still shows %d items after unstarring", len(list.Items))
	}
}

// Picking under the Favourites filter must mean what the page shows: "Pick all", "Clear all"
// and a shift-click range may only touch the starred photos in view, not the hidden ones
// between them.
func TestPickingUnderFavouritesFilterOnlyTouchesFavourites(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedAlbums(t, server, store.Album{ID: "holiday", Title: "Holiday", SyncMode: store.SyncPicked})
	keys := seedItems(t, server, "holiday", 6)
	for _, key := range []string{keys[1], keys[4]} {
		if err := server.store.SetItemFavourite(key, true); err != nil {
			t.Fatalf("starring %s: %v", key, err)
		}
	}
	cookie := login(t, handler)

	assertSelected := func(want ...string) {
		t.Helper()
		selected, err := server.store.SelectionIn("holiday")
		if err != nil {
			t.Fatalf("reading the selection: %v", err)
		}
		if len(selected) != len(want) {
			t.Fatalf("the selection holds %v, want %v", selected, want)
		}
		for _, key := range want {
			if !selected[key] {
				t.Fatalf("the selection holds %v, want %v", selected, want)
			}
		}
	}

	rec := postJSON(handler, "/album/holiday/picks?favourites=only",
		pickRequest{Scope: "album", Selected: true}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("picking all favourites returned %d: %s", rec.Code, rec.Body.String())
	}
	assertSelected(keys[1], keys[4])

	rec = postJSON(handler, "/album/holiday/picks?favourites=only",
		pickRequest{Scope: "album", Selected: false}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("clearing all favourites returned %d: %s", rec.Code, rec.Body.String())
	}
	assertSelected()

	rec = postJSON(handler, "/album/holiday/picks?favourites=only",
		pickRequest{Range: &pickRange{From: keys[0], To: keys[5]}, Selected: true}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("picking a favourite range returned %d: %s", rec.Code, rec.Body.String())
	}
	assertSelected(keys[1], keys[4])

	rec = postJSON(handler, "/album/holiday/picks",
		pickRequest{Scope: "album", Selected: true}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("picking the whole album returned %d: %s", rec.Code, rec.Body.String())
	}
	selected, err := server.store.SelectionIn("holiday")
	if err != nil {
		t.Fatalf("reading the selection: %v", err)
	}
	if len(selected) != len(keys) {
		t.Errorf("the unfiltered pick all holds %d items, want %d", len(selected), len(keys))
	}
}
