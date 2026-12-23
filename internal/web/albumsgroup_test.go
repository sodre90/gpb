package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gpb/internal/store"
)

// seedGroupingAlbums gives two albums whose orders disagree: the followed one is older and
// has fewer items, so every column that puts it first is the grouping at work and not luck.
func seedGroupingAlbums(t *testing.T, server *Server) {
	t.Helper()
	seedAlbums(t, server,
		store.Album{ID: "new", Title: "Newer plain", CreatedAt: time.Now(), ItemCount: 90},
		store.Album{ID: "old", Title: "Older followed", CreatedAt: time.Now().AddDate(-3, 0, 0), ItemCount: 4},
	)
	if err := server.store.SetAlbumSyncMode("old", store.SyncAll); err != nil {
		t.Fatalf("following an album: %v", err)
	}
}

func followedFirst(t *testing.T, body string) bool {
	t.Helper()
	followed, plain := strings.Index(body, "Older followed"), strings.Index(body, "Newer plain")
	if followed < 0 || plain < 0 {
		t.Fatalf("the page is missing an album; body was:\n%s", body)
	}
	return followed < plain
}

func groupingCookieIn(recorder *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == groupingCookie {
			return cookie
		}
	}
	return nil
}

func TestGroupingLeadsWithFollowedAlbumsUnderAnyColumn(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	for _, path := range []string{
		"/albums?group=followed",
		"/albums?group=followed&sort=created&dir=desc",
		"/albums?group=followed&sort=title&dir=desc",
		"/albums?group=followed&sort=items&dir=desc",
	} {
		if body := get(handler, path, cookie).Body.String(); !followedFirst(t, body) {
			t.Errorf("%s did not lead with the followed album", path)
		}
	}
}

func TestWithGroupingOffTheOrderIsTheColumnAlone(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	if body := get(handler, "/albums?group=none", cookie).Body.String(); followedFirst(t, body) {
		t.Error("with grouping off the older followed album still led a newest-first list")
	}
}

func TestFavouritesLeadWhetherOrNotAlbumsAreGrouped(t *testing.T) {
	server, _ := testServer(t)
	seedAlbums(t, server,
		store.Album{ID: "star", Title: "Starred", CreatedAt: time.Now().AddDate(-9, 0, 0)},
		store.Album{ID: "follow", Title: "Followed", CreatedAt: time.Now()},
	)
	if err := server.store.SetAlbumSyncMode("follow", store.SyncAll); err != nil {
		t.Fatalf("following an album: %v", err)
	}
	if err := server.store.SetAlbumFavourite("star", true); err != nil {
		t.Fatalf("starring an album: %v", err)
	}

	for _, grouped := range []bool{true, false} {
		view, err := server.albumsView(albumsQuery{GroupFollowed: grouped})
		if err != nil {
			t.Fatalf("building the view: %v", err)
		}
		if view.Albums[0].ID != "star" {
			t.Errorf("grouped=%v led with %q, want the favourite", grouped, view.Albums[0].ID)
		}
	}
}

func TestTheGroupingIsOnUnlessSomethingSaysOtherwise(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	if body := get(handler, "/albums", cookie).Body.String(); !followedFirst(t, body) {
		t.Error("with no parameter and no cookie the followed album did not lead")
	}

	request := httptest.NewRequest(http.MethodGet, "/albums", nil)
	request.AddCookie(cookie)
	request.AddCookie(&http.Cookie{Name: groupingCookie, Value: ungrouped})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if followedFirst(t, recorder.Body.String()) {
		t.Error("a remembered choice of none was ignored")
	}

	if order := queryFrom(httptest.NewRequest("GET", "/albums?group=sideways", nil)); !order.GroupFollowed {
		t.Error("an unknown group value turned the grouping off")
	}
	withCookie := httptest.NewRequest("GET", "/albums?group=followed", nil)
	withCookie.AddCookie(&http.Cookie{Name: groupingCookie, Value: ungrouped})
	if order := queryFrom(withCookie); !order.GroupFollowed {
		t.Error("the cookie beat an explicit parameter")
	}
}

func TestAnExplicitGroupingIsRememberedAndNothingElseIs(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	remembered := groupingCookieIn(get(handler, "/albums?group=none", cookie))
	if remembered == nil {
		t.Fatal("an explicit group parameter set no cookie")
	}
	if remembered.Value != ungrouped || remembered.Path != "/" || !remembered.HttpOnly ||
		remembered.SameSite != http.SameSiteLaxMode || remembered.Secure ||
		remembered.MaxAge != int((365*24*time.Hour).Seconds()) {
		t.Errorf("the cookie was %+v, want none, path /, HttpOnly, Lax, not Secure, one year", remembered)
	}

	for _, path := range []string{"/albums", "/albums?group=sideways", "/albums?sort=title"} {
		if groupingCookieIn(get(handler, path, cookie)) != nil {
			t.Errorf("%s set the grouping cookie without an explicit choice", path)
		}
	}
}

func TestSigningOutLeavesTheGroupingAlone(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	if groupingCookieIn(postForm(handler, "/logout", nil, cookie)) != nil {
		t.Error("logging out touched the grouping cookie")
	}
}

func TestEveryLinkAndFormOnTheListCarriesTheGrouping(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	body := get(handler, "/albums?group=none", cookie).Body.String()
	for _, want := range []string{
		`href="/albums?dir=desc&amp;group=none&amp;sort=items"`,
		`href="/albums?favourites=only&amp;group=none"`,
		`class="albums-grouping" href="/albums?group=followed"`,
		`action="/album/old/mode?group=none"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the list is missing %q", want)
		}
	}
	if strings.Contains(body, `class="albums-grouping" href="/albums?group=followed" aria-current`) {
		t.Error("the toggle claims grouping is on when it is off")
	}

	on := get(handler, "/albums?group=followed", cookie).Body.String()
	if !strings.Contains(on, `class="albums-grouping" href="/albums?group=none" aria-current="true"`) {
		t.Error("the toggle does not show grouping as on, or does not offer to turn it off")
	}
}

func TestTheTopBarOpensAlbumsInTheRememberedGrouping(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	if body := get(handler, "/", cookie).Body.String(); !strings.Contains(body, `<a href="/albums?group=followed"`) {
		t.Error("with nothing remembered the top bar does not open Albums grouped")
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	request.AddCookie(&http.Cookie{Name: groupingCookie, Value: ungrouped})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `<a href="/albums?group=none"`) {
		t.Errorf("the top bar ignores the remembered grouping; body was:\n%s", recorder.Body.String())
	}

	live := httptest.NewRequest(http.MethodGet, "/live/nav?on=%2Falbums", nil)
	live.AddCookie(cookie)
	live.AddCookie(&http.Cookie{Name: groupingCookie, Value: ungrouped})
	liveRecorder := httptest.NewRecorder()
	handler.ServeHTTP(liveRecorder, live)
	if !strings.Contains(liveRecorder.Body.String(), `<a href="/albums?group=none" aria-current="page"`) {
		t.Errorf("the live top bar loses the grouping or the current page; body was:\n%s", liveRecorder.Body.String())
	}
}

func TestTheTopBarMatchesTheGroupingTheToggleJustAskedFor(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	seedGroupingAlbums(t, server)
	cookie := login(t, handler)

	cases := []struct {
		name   string
		path   string
		cookie string
		want   string
	}{
		{"none without cookie", "/albums?group=none", "", `<a href="/albums?group=none" aria-current="page"`},
		{"none overriding followed cookie", "/albums?group=none", groupedFollowed, `<a href="/albums?group=none" aria-current="page"`},
		{"followed overriding none cookie", "/albums?group=followed", ungrouped, `<a href="/albums?group=followed" aria-current="page"`},
		{"invalid value keeps none cookie", "/albums?group=sideways", ungrouped, `<a href="/albums?group=none" aria-current="page"`},
	}

	for _, tc := range cases {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.AddCookie(cookie)
		if tc.cookie != "" {
			request.AddCookie(&http.Cookie{Name: groupingCookie, Value: tc.cookie})
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if !strings.Contains(recorder.Body.String(), tc.want) {
			t.Errorf("%s: top bar is missing %q; body was:\n%s", tc.name, tc.want, recorder.Body.String())
		}
	}
}

// The top bar picks each icon by page, and the Albums link carries a query the others do not.
func TestTheAlbumsLinkKeepsItsOwnIconWhateverGroupingItCarries(t *testing.T) {
	server, _ := testServer(t)
	request := httptest.NewRequest(http.MethodGet, "/albums?group=none", nil)
	for _, item := range server.nav("/albums", 0, request) {
		if item.Label != "Albums" {
			continue
		}
		if item.Page != albumsPath || item.Href != "/albums?group=none" {
			t.Errorf("Albums item has page %q and link %q", item.Page, item.Href)
		}
		return
	}
	t.Error("the top bar has no Albums item")
}

func TestThePhoneTabBarOpensAlbumsInTheRememberedGrouping(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	cookie := login(t, handler)

	request := httptest.NewRequest(http.MethodGet, "/photos", nil)
	request.AddCookie(cookie)
	request.AddCookie(&http.Cookie{Name: groupingCookie, Value: ungrouped})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if body := recorder.Body.String(); !strings.Contains(body, `class="tabbar-item" href="/albums?group=none"`) {
		t.Error("the tab bar opens Albums without the grouping this browser chose")
	}
}
