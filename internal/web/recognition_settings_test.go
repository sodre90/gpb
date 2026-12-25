package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"gpb/internal/config"
	"gpb/internal/store"
)

// recognitionForm is the settings form as the page sends it back untouched.
func recognitionForm(w *recognitionWorld) url.Values {
	form := validSettingsForm()
	form.Set("search_url", shownAddress(w.server.cfg.Search.URL))
	form.Set("search_model", w.server.cfg.Search.Model)
	form.Set("search_api_key", "")
	form.Set("faces_url", shownAddress(w.server.cfg.Faces.URL))
	form.Set("faces_model", w.server.cfg.Faces.Model)
	descriptions := w.server.cfg.Descriptions
	form.Set("descriptions_url", shownAddress(descriptions.URL))
	form.Set("descriptions_model", descriptions.Model)
	form.Set("descriptions_api_key", "")
	form.Set("descriptions_language", descriptions.Language)
	form.Set("descriptions_from", descriptions.From)
	form.Set("descriptions_until", descriptions.Until)
	if descriptions.Wake {
		form.Set("descriptions_wake", "1")
	}
	return form
}

func (w *recognitionWorld) save(form url.Values) config.Config {
	w.t.Helper()
	recorder := postForm(w.handler, "/settings", form, w.cookie)
	if recorder.Code != http.StatusSeeOther {
		w.t.Fatalf("saving returned %d: %s", recorder.Code, readable(recorder.Body.String()))
	}
	return w.onDisk()
}

func (w *recognitionWorld) onDisk() config.Config {
	w.t.Helper()
	saved, err := config.Load(w.server.cfg.DataDir())
	if err != nil {
		w.t.Fatal(err)
	}
	return saved
}

func TestTheSearchKeyIsNeverInAnyPage(t *testing.T) {
	w := searchableWorld(t)
	ada := w.personIn("Ada", map[int]int8{adasLook: 127}, "dog")

	for _, path := range []string{
		"/", "/settings", "/photos", "/photos?find=dog", personPage(ada), "/people", "/people?merge=" + number(ada),
		"/api/v1/status", "/api/v1/people", "/api/v1/photos/search?find=dog",
	} {
		if strings.Contains(w.page(path), testSearchKey) {
			t.Errorf("GET %s shows the search key", path)
		}
	}
	wantAll(t, sentences(w.page("/settings")), "one is set; leave this empty to keep it",
		`name="search_api_key_clear"`)

	refused := recognitionForm(w)
	refused.Set("keepalive_interval", "soon")
	refused.Set("search_api_key", "sk-typed-and-then-refused")
	page := postForm(w.handler, "/settings", refused, w.cookie).Body.String()
	wantNone(t, page, testSearchKey, "sk-typed-and-then-refused")
}

func TestTheSearchKeyIsKeptReplacedAndForgotten(t *testing.T) {
	w := newRecognitionWorld(t)

	if kept := w.save(recognitionForm(w)); kept.Search.APIKey != testSearchKey {
		t.Error("saving with the field empty lost the key")
	}

	replacing := recognitionForm(w)
	replacing.Set("search_api_key", "sk-new")
	if replaced := w.save(replacing); replaced.Search.APIKey != "sk-new" {
		t.Error("a typed key was not saved")
	}

	forgetting := recognitionForm(w)
	forgetting.Set("search_api_key_clear", "1")
	if forgotten := w.save(forgetting); forgotten.Search.APIKey != "" {
		t.Error("forget it did not forget the key")
	}
}

func TestTheAddressesAndModelsAreSaved(t *testing.T) {
	w := newRecognitionWorld(t)

	changed := recognitionForm(w)
	changed.Set("search_url", " http://gpb-search:8000/v1 ")
	changed.Set("search_model", "another-model")
	changed.Set("faces_url", "")
	changed.Set("faces_model", "")
	saved := w.save(changed)

	want := config.Search{URL: "http://gpb-search:8000/v1", Model: "another-model", APIKey: testSearchKey}
	if saved.Search != want {
		t.Errorf("search saved as %+v", saved.Search)
	}
	if saved.Faces != (config.Faces{Model: faceModelInTests}) {
		t.Errorf("faces saved as %+v, want no address and the model kept", saved.Faces)
	}

	wrong := recognitionForm(w)
	wrong.Set("faces_url", "gpb-faces:3003")
	refused := postForm(w.handler, "/settings", wrong, w.cookie)
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("an address with no scheme returned %d, want 400", refused.Code)
	}
	wantAll(t, sentences(refused.Body.String()), "faces.url is not an http or https address")
}

func TestCredentialsInAnAddressAreNotShownAndAreKept(t *testing.T) {
	const secret = "http://gpb:s3cret@gpb-search:8000"
	w := newRecognitionWorld(t, func(cfg *config.Config) { cfg.Search.URL = secret })

	page := w.page("/settings")
	wantNone(t, page, "s3cret", "gpb:s3cret")
	wantAll(t, page, `value="http://hidden@gpb-search:8000"`)

	if saved := w.save(recognitionForm(w)); saved.Search.URL != secret {
		t.Errorf("saving the address as shown changed it to one of %d characters", len(saved.Search.URL))
	}
}

func TestAChangeWaitsForARestartAndThePageSaysSo(t *testing.T) {
	w := searchableWorld(t)
	const waits = "These settings changed after gpb started. They take effect when it next starts"

	before := sentences(w.page("/settings"))
	wantNone(t, before, waits)
	wantAll(t, before, "4 backed-up files looked at", "The service has not been asked anything since gpb started.")

	w.page("/photos?find=dog")

	changed := recognitionForm(w)
	changed.Set("search_url", "http://gpb-search:8000")
	w.save(changed)
	after := sentences(w.page("/settings"))
	wantAll(t, after, waits)
	wantNone(t, after, "backed-up files looked at")
}

func TestTheSettingsPageSaysHowEachServiceIsDoing(t *testing.T) {
	w := searchableWorld(t)

	body := sentences(w.page("/settings"))

	wantAll(t, body, "Photo search, faces and descriptions", "3 of 4 backed-up files looked at",
		"0 of 4 backed-up files looked at", "nowhere else", "non-commercial use only", "asks for no password")

	off := newRecognitionWorld(t, bothOff)
	quiet := sentences(off.page("/settings"))
	wantAll(t, quiet, "Photo search, faces and descriptions", `id="search_url" name="search_url" value=""`)
	wantNone(t, quiet, "backed-up files looked at", "Delete all face data", "Start again",
		"backed-up files described", "Delete all descriptions")
}

func TestFaceDataNotYetAnybodysCanStillBeDeleted(t *testing.T) {
	w := newRecognitionWorld(t, bothOff)
	w.backUp("one")
	if err := w.server.store.EditFaces(func(edit *store.FaceEdit) error {
		_, err := edit.AddFace(store.Face{MediaKey: "one", Score: 0.9,
			Vector: axes(faceVectorWidth, map[int]int8{adasLook: 127})})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantAll(t, w.page("/settings"), "Delete all face data")
}

func TestDeletingAllFaceData(t *testing.T) {
	seeded := func(t *testing.T) *recognitionWorld {
		w := newRecognitionWorld(t)
		w.backUp("one")
		w.personIn("Ada", map[int]int8{adasLook: 127}, "one")
		return w
	}
	left := func(w *recognitionWorld) (faces int, stopped bool) {
		faces, err := w.server.store.FaceCount()
		if err != nil {
			w.t.Fatal(err)
		}
		if stopped, err = w.server.store.FaceScanningStopped(); err != nil {
			w.t.Fatal(err)
		}
		return faces, stopped
	}

	t.Run("not without the confirmation", func(t *testing.T) {
		w := seeded(t)
		refused := postForm(w.handler, "/settings/faces/delete", url.Values{"stop": {"1"}}, w.cookie)
		if refused.Code != http.StatusBadRequest {
			t.Errorf("returned %d, want 400", refused.Code)
		}
		if faces, stopped := left(w); faces != 1 || stopped {
			t.Errorf("%d faces left, stopped %v", faces, stopped)
		}
	})

	t.Run("and stop looking", func(t *testing.T) {
		w := seeded(t)
		page := w.page("/settings")
		wantAll(t, page, `name="stop" value="1" checked form="delete-faces"`,
			`name="confirm" value="1" required form="delete-faces"`)
		if !outsideTheSettingsForm(page, "delete-faces") {
			t.Error("the delete button belongs to the settings form, where Enter could press it")
		}

		deleted := postForm(w.handler, "/settings/faces/delete", url.Values{"confirm": {"1"}, "stop": {"1"}}, w.cookie)
		wantRedirect(t, deleted, "/settings")
		if faces, stopped := left(w); faces != 0 || !stopped {
			t.Errorf("%d faces left, stopped %v", faces, stopped)
		}
		after := w.page("/settings")
		wantAll(t, sentences(after), "Looking for faces is stopped", `form="start-faces">Start again`)
		if !outsideTheSettingsForm(after, "start-faces") {
			t.Error("Start again belongs to the settings form")
		}

		started := postForm(w.handler, "/settings/faces/start", url.Values{}, w.cookie)
		wantRedirect(t, started, "/settings")
		if _, stopped := left(w); stopped {
			t.Error("Start again left it stopped")
		}
		wantNone(t, w.page("/settings"), "Start again")
	})

	t.Run("and start over", func(t *testing.T) {
		w := seeded(t)
		postForm(w.handler, "/settings/faces/delete", url.Values{"confirm": {"1"}}, w.cookie)
		if faces, stopped := left(w); faces != 0 || stopped {
			t.Errorf("%d faces left, stopped %v", faces, stopped)
		}
	})
}

// outsideTheSettingsForm reports whether the named form opens only after the settings form has
// closed.
func outsideTheSettingsForm(page, id string) bool {
	settings := regexp.MustCompile(`(?s)<form method="post" action="/settings" class="settings-form">.*?</form>`)
	inside := settings.FindString(page)
	return inside != "" && !strings.Contains(inside, `id="`+id+`"`) && strings.Contains(page, `id="`+id+`"`) &&
		!strings.Contains(inside, "<form method=\"post\" action=\"/settings/faces")
}
