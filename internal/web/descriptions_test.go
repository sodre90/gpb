package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gpb/internal/config"
	"gpb/internal/recognition"
	"gpb/internal/store"
)

const deleteDescriptions = "/settings/descriptions/delete"

// standingDescriber is a writer of descriptions caught in one state, which a real one reaches only
// by running against a server for a night.
type standingDescriber struct {
	status  recognition.DescriberStatus
	failure error
}

func (d standingDescriber) Of(store.MediaItem) (recognition.Description, error) {
	return recognition.Description{State: recognition.DescriptionOff}, d.failure
}

func (d standingDescriber) Status() (recognition.DescriberStatus, error) { return d.status, d.failure }

func (d standingDescriber) DeleteAll() error { return d.failure }

func TestThePhotoInfoAnswerSaysHowFarTheDescriptionHasGot(t *testing.T) {
	for name, expected := range map[string]struct {
		settings []worldSetting
		arrange  func(w *recognitionWorld)
		want     string
	}{
		"waiting": {
			settings: []worldSetting{describing}, arrange: func(w *recognitionWorld) {},
			want: `{"description_state":"waiting","people":[],"people_state":"off"}`},
		"described": {
			settings: []worldSetting{describing},
			arrange:  func(w *recognitionWorld) { w.described("one", "A dog on a beach.") },
			want:     `{"description":"A dog on a beach.","description_state":"done","people":[],"people_state":"off"}`},
		"asked about in vain": {
			settings: []worldSetting{describing},
			arrange:  func(w *recognitionWorld) { w.failedToDescribe("one") },
			want:     `{"description_state":"done","people":[],"people_state":"off"}`},
		"described in another language, and waiting": {
			settings: []worldSetting{describing},
			arrange: func(w *recognitionWorld) {
				w.recordDescription(store.PictureDescription{MediaKey: "one", Text: "Ein Hund.", MadeBy: "mistral-5-nano in German"})
			},
			want: `{"description":"Ein Hund.","description_state":"waiting","people":[],"people_state":"off"}`},
		"switched off": {
			arrange: func(w *recognitionWorld) {},
			want:    `{"description_state":"off","people":[],"people_state":"off"}`},
		"stored under other settings, and switched off": {
			arrange: func(w *recognitionWorld) {
				w.recordDescription(store.PictureDescription{MediaKey: "one", Text: "Ein Hund.", MadeBy: "mistral-5-nano in German"})
			},
			want: `{"description":"Ein Hund.","description_state":"off","people":[],"people_state":"off"}`},
	} {
		w := newRecognitionWorld(t, append([]worldSetting{bothOff}, expected.settings...)...)
		w.backUp("one")
		expected.arrange(w)

		recorder := w.api(http.MethodGet, infoPath("one"), nil)

		if got := strings.TrimSpace(recorder.Body.String()); recorder.Code != http.StatusOK || got != expected.want {
			t.Errorf("%s: returned %d\n%s\nwant\n%s", name, recorder.Code, got, expected.want)
		}
	}
}

func TestThePhotoInfoPromisesNoDescriptionOfAPhotoThatIsNotBackedUp(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	listed := store.MediaItem{MediaKey: "listed", Filename: "listed.jpg", CapturedAt: newestInTheWorld}
	if err := w.server.store.UpsertItem(listed, newestInTheWorld); err != nil {
		t.Fatal(err)
	}

	if state := w.apiObject(http.MethodGet, infoPath("listed"), nil)["description_state"]; state != "off" {
		t.Errorf("description_state = %v, want off", state)
	}
}

func TestADescriptionThatCannotBeReadFailsThePhotoInfo(t *testing.T) {
	w := newRecognitionWorld(t)
	w.backUp("one")
	w.server.describer = standingDescriber{failure: errors.New("the database is locked")}

	wantAPIError(t, w, http.MethodGet, infoPath("one"), nil, http.StatusInternalServerError)
}

func TestTheDescriptionSettingsAreSaved(t *testing.T) {
	w := newRecognitionWorld(t)
	changed := recognitionForm(w)
	for field, value := range map[string]string{
		"descriptions_url":      " http://gpb-descriptions:8000/v1 ",
		"descriptions_model":    "another-model",
		"descriptions_api_key":  "sk-new-descriptions",
		"descriptions_language": " English and German ",
		"descriptions_from":     "22:30",
		"descriptions_until":    "06:15",
	} {
		changed.Set(field, value)
	}
	changed.Del("descriptions_wake")

	want := config.Descriptions{URL: "http://gpb-descriptions:8000/v1", Model: "another-model",
		APIKey: "sk-new-descriptions", Language: "English and German", From: "22:30", Until: "06:15"}
	if saved := w.save(changed).Descriptions; saved != want {
		t.Errorf("saved %+v, want %+v", saved, want)
	}
	wantAll(t, sentences(w.page("/settings")),
		`name="descriptions_url" value="http://gpb-descriptions:8000/v1"`, `name="descriptions_model" value="another-model"`,
		`name="descriptions_language" value="English and German"`, `name="descriptions_from" value="22:30"`,
		`name="descriptions_until" value="06:15"`, `name="descriptions_wake" value="1" > Wake the server if it sleeps`)

	changed.Set("descriptions_wake", "1")
	changed.Set("descriptions_from", "")
	changed.Set("descriptions_until", "")
	changed.Set("descriptions_model", "")
	saved := w.save(changed).Descriptions
	if !saved.Wake || saved.From != "" || saved.Until != "" || saved.Model != "another-model" {
		t.Errorf("saved %+v, want waking on, no hours and the model kept", saved)
	}
	wantAll(t, sentences(w.page("/settings")), `name="descriptions_wake" value="1" checked> Wake the server`)
}

func TestAPageOpenedBeforeTheUpgradeLeavesTheDescriptionSettingsAlone(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	before := w.onDisk().Descriptions

	if after := w.save(validSettingsForm()).Descriptions; after != before || !after.Wake || after.APIKey == "" {
		t.Errorf("a form without the fields changed the settings from %+v to %+v", before, after)
	}
}

func TestTheDescriptionKeyStaysWithItsAddress(t *testing.T) {
	const address = "http://gpb-descriptions:8000"
	w := newRecognitionWorld(t, describing, func(cfg *config.Config) { cfg.Descriptions.URL = address })

	for name, expected := range map[string]struct {
		fields    map[string]string
		key       string
		forgotten bool
	}{
		"left empty":                  {key: testDescriptionKey},
		"a new one typed":             {fields: map[string]string{"descriptions_api_key": "sk-new"}, key: "sk-new"},
		"forget it":                   {fields: map[string]string{"descriptions_api_key_clear": "1"}},
		"a trailing slash":            {fields: map[string]string{"descriptions_url": address + "/"}, key: testDescriptionKey},
		"a trailing /v1":              {fields: map[string]string{"descriptions_url": address + "/v1"}, key: testDescriptionKey},
		"a trailing /v1/":             {fields: map[string]string{"descriptions_url": address + "/v1/"}, key: testDescriptionKey},
		"another host":                {fields: map[string]string{"descriptions_url": "http://elsewhere:8000"}, forgotten: true},
		"another port":                {fields: map[string]string{"descriptions_url": "http://gpb-descriptions:8001"}, forgotten: true},
		"another scheme":              {fields: map[string]string{"descriptions_url": "https://gpb-descriptions:8000"}, forgotten: true},
		"another path":                {fields: map[string]string{"descriptions_url": address + "/chat"}, forgotten: true},
		"no address":                  {fields: map[string]string{"descriptions_url": ""}, forgotten: true},
		"another host with a new key": {fields: map[string]string{"descriptions_url": "http://elsewhere:8000", "descriptions_api_key": "sk-new"}, key: "sk-new"},
		"another host and forget it":  {fields: map[string]string{"descriptions_url": "http://elsewhere:8000", "descriptions_api_key_clear": "1"}},
	} {
		if err := w.server.cfg.Save(); err != nil {
			t.Fatal(err)
		}
		form := recognitionForm(w)
		for field, value := range expected.fields {
			form.Set(field, value)
		}

		recorder := postForm(w.handler, "/settings", form, w.cookie)

		if recorder.Code != http.StatusSeeOther {
			t.Errorf("%s: saving returned %d: %s", name, recorder.Code, readable(recorder.Body.String()))
			continue
		}
		if got := w.onDisk().Descriptions.APIKey; got != expected.key {
			t.Errorf("%s: the key is %q, want %q", name, got, expected.key)
		}
		redirected := recorder.Header().Get("Location")
		notice, err := url.QueryUnescape(redirected)
		if err != nil {
			t.Fatal(err)
		}
		if said := strings.Contains(notice, "its key was forgotten"); said != expected.forgotten {
			t.Errorf("%s: the notice saying the key was forgotten is %v: %s", name, said, notice)
		}
		wantNone(t, notice, testDescriptionKey, "sk-new")
	}
}

func TestCredentialsInADescriptionAddressAreNotShownAndAreKept(t *testing.T) {
	const secret = "http://gpb:s3cret@gpb-descriptions:8000"
	w := newRecognitionWorld(t, describing, func(cfg *config.Config) { cfg.Descriptions.URL = secret })

	page := w.page("/settings")
	wantNone(t, page, "s3cret")
	wantAll(t, page, `value="http://hidden@gpb-descriptions:8000"`)

	saved := w.save(recognitionForm(w)).Descriptions
	if saved.URL != secret || saved.APIKey != testDescriptionKey {
		t.Errorf("saving the address as shown changed the address to one of %d characters, or lost the key", len(saved.URL))
	}
}

func TestTheDescriptionKeyIsNeverInAnyPage(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	w.backUp("one")
	w.described("one", "A dog on a beach.")

	for _, path := range []string{"/", "/settings", "/photos", "/api/v1/status", "/api/v1/people", infoPath("one")} {
		if strings.Contains(w.page(path), testDescriptionKey) {
			t.Errorf("GET %s shows the description key", path)
		}
	}
	wantAll(t, sentences(w.page("/settings")), `name="descriptions_api_key_clear"`)

	refused := recognitionForm(w)
	refused.Set("descriptions_from", "soon")
	refused.Set("descriptions_until", "later")
	refused.Set("descriptions_api_key", "sk-typed-and-then-refused")
	page := postForm(w.handler, "/settings", refused, w.cookie).Body.String()
	wantNone(t, page, testDescriptionKey, "sk-typed-and-then-refused")
}

func TestDescriptionSettingsThatCannotWorkAreRefusedWithASentence(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	before := w.onDisk().Descriptions
	const badHours = "descriptions.from and descriptions.until must both be HH:MM, or both be empty"

	for name, expected := range map[string]struct {
		fields   map[string]string
		sentence string
	}{
		"not a time":        {map[string]string{"descriptions_from": "23", "descriptions_until": "07:00"}, badHours},
		"one end only":      {map[string]string{"descriptions_from": "23:00"}, badHours},
		"no time at all":    {map[string]string{"descriptions_from": "08:00", "descriptions_until": "08:00"}, "cannot be the same time"},
		"no language":       {map[string]string{"descriptions_language": "  "}, "descriptions.language cannot be empty"},
		"a long language":   {map[string]string{"descriptions_language": strings.Repeat("a", 61)}, "at most 60 characters"},
		"not an http place": {map[string]string{"descriptions_url": "gpb-descriptions:8000"}, "descriptions.url is not an http or https address"},
	} {
		form := recognitionForm(w)
		for field, value := range expected.fields {
			form.Set(field, value)
		}

		refused := postForm(w.handler, "/settings", form, w.cookie)

		if refused.Code != http.StatusBadRequest {
			t.Errorf("%s returned %d, want 400", name, refused.Code)
		}
		wantAll(t, sentences(refused.Body.String()), expected.sentence)
		if after := w.onDisk().Descriptions; after != before {
			t.Errorf("%s: a refused form changed the settings to %+v", name, after)
		}
	}
}

func TestTheSettingsPageCountsTheDescriptions(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	w.backUp("one", "two", "three")
	w.described("one", "A dog on a beach.")
	w.failedToDescribe("two")

	body := sentences(w.page("/settings"))

	wantAll(t, body, "1 of 3 backed-up files described; 1 more could not be described.",
		"gpb writes the rest as it gets to them, newest first.", "Delete all descriptions")
}

func TestTheSettingsPageSaysWhenTheHoursBeginAgain(t *testing.T) {
	now := time.Now()
	w := newRecognitionWorld(t, describing, func(cfg *config.Config) {
		cfg.Descriptions.From = now.Add(2 * time.Hour).Format("15:04")
		cfg.Descriptions.Until = now.Add(3 * time.Hour).Format("15:04")
	})
	w.backUp("one")
	hours, err := w.server.cfg.Descriptions.Hours()
	if err != nil {
		t.Fatal(err)
	}

	wantAll(t, sentences(w.page("/settings")), "0 of 1 backed-up files described.",
		"gpb writes again at "+humanClock(hours.NextStart(now))+".")
}

func TestTheSettingsPageSaysWhatTheWriterOfDescriptionsIsDoing(t *testing.T) {
	until := time.Now().Add(time.Hour)
	at := humanClock(until)
	half := store.ScanProgress{Library: 4, Scanned: 2}
	all := store.ScanProgress{Library: 4, Scanned: 4}
	const (
		refusal       = "The description service did not answer: the connection was refused."
		unlisted      = "The description service does not list a model called mistral-5-nano."
		writes        = "gpb writes the rest as it gets to them, newest first."
		writesAgain   = "gpb writes again at "
		willTry       = "gpb will try again at "
		waitsForModel = "gpb is waiting: its model is not loaded, or another one is being loaded."
		asleep        = "The server sleeps, and gpb may not wake it."
		busy          = "The service is busy or not ready; gpb will try again shortly."
		everything    = "Everything backed up has been described."
		nothing       = "Nothing is waiting to be described."
	)
	sentencesAboutDoing := []string{writes, writesAgain, willTry, waitsForModel, asleep, busy, everything, nothing}
	w := newRecognitionWorld(t, describing)

	for name, expected := range map[string]struct {
		activity recognition.Activity
		progress store.ScanProgress
		problem  string
		says     string
	}{
		"writing":                        {activity: recognition.Writing, progress: half, says: writes},
		"writing with a problem":         {activity: recognition.Writing, progress: half, problem: unlisted},
		"outside its hours":              {activity: recognition.OutsideHours, progress: half, says: writesAgain + at + "."},
		"outside its hours, all done":    {activity: recognition.OutsideHours, progress: all, says: everything},
		"outside its hours, given up":    {activity: recognition.OutsideHours, progress: half, problem: refusal, says: writesAgain + at + "."},
		"waiting for the model":          {activity: recognition.WaitingForModel, progress: half, says: waitsForModel},
		"waiting after a failed try":     {activity: recognition.WaitingForModel, progress: half, problem: refusal, says: waitsForModel},
		"a model the server has not got": {activity: recognition.ModelUnknown, progress: half, problem: unlisted},
		"a server that sleeps":           {activity: recognition.ServerAsleep, progress: half, says: asleep},
		"busy":                           {activity: recognition.ServiceBusy, progress: half, says: busy},
		"given up":                       {activity: recognition.GivenUp, progress: half, problem: refusal, says: willTry + at + "."},
		"given up without a problem":     {activity: recognition.GivenUp, progress: half, says: willTry + at + "."},
		"all described":                  {activity: recognition.AllDescribed, progress: all, says: everything},
		"all asked about, one in vain": {activity: recognition.AllDescribed,
			progress: store.ScanProgress{Library: 4, Scanned: 4, Unreadable: 1}, says: nothing},
		"nothing backed up": {activity: recognition.AllDescribed, says: nothing},
	} {
		w.server.describer = standingDescriber{status: recognition.DescriberStatus{
			On: true, Activity: expected.activity, Until: until, Problem: expected.problem,
			ScanProgress: expected.progress,
		}}

		body := sentences(w.page("/settings"))

		besideTheProblem := body
		if expected.problem != "" {
			wantAll(t, body, expected.problem)
			besideTheProblem = strings.ReplaceAll(body, expected.problem, "")
		}
		for _, sentence := range sentencesAboutDoing {
			said := strings.Contains(besideTheProblem, sentence)
			meant := expected.says != "" && strings.HasPrefix(expected.says, sentence)
			if said != meant {
				t.Errorf("%s: the page saying %q is %v", name, sentence, said)
			}
		}
		if expected.says != "" {
			wantAll(t, body, expected.says)
		}
	}
}

func TestDescriptionsThatCannotBeCountedDoNotTakeTheSettingsPageWithThem(t *testing.T) {
	w := newRecognitionWorld(t)
	w.server.describer = standingDescriber{failure: errors.New("the database is locked")}

	wantAll(t, sentences(w.page("/settings")), "How the descriptions are doing cannot be read just now.",
		"Delete all descriptions", `name="descriptions_url"`)

	failed := postForm(w.handler, deleteDescriptions, url.Values{"confirm": {"1"}}, w.cookie)
	if failed.Code != http.StatusInternalServerError {
		t.Errorf("a deletion that failed returned %d, want 500", failed.Code)
	}
	wantAll(t, sentences(failed.Body.String()), "The database is locked")
}

func TestAChangeOfDescriptionSettingsWaitsForARestartAndThePageSaysSo(t *testing.T) {
	w := newRecognitionWorld(t, describing)
	w.backUp("one")
	wantAll(t, sentences(w.page("/settings")), "0 of 1 backed-up files described.")

	changed := recognitionForm(w)
	changed.Set("descriptions_language", "German")
	w.save(changed)

	after := sentences(w.page("/settings"))
	wantAll(t, after, "These settings changed after gpb started.", "Delete all descriptions")
	wantNone(t, after, "backed-up files described", "backed-up files looked at", "gpb writes the rest")
}

func TestDeletingAllDescriptions(t *testing.T) {
	seeded := func(t *testing.T, settings ...worldSetting) *recognitionWorld {
		w := newRecognitionWorld(t, settings...)
		w.backUp("one")
		w.described("one", "A dog on a beach.")
		return w
	}
	left := func(w *recognitionWorld) bool {
		any, err := w.server.store.AnyDescriptions()
		if err != nil {
			w.t.Fatal(err)
		}
		return any
	}
	noticeAfterDeleting := func(w *recognitionWorld) string {
		deleted := postForm(w.handler, deleteDescriptions, url.Values{"confirm": {"1"}}, w.cookie)
		wantRedirect(w.t, deleted, "/settings")
		if left(w) {
			w.t.Error("the descriptions are still there")
		}
		notice, err := url.QueryUnescape(deleted.Header().Get("Location"))
		if err != nil {
			w.t.Fatal(err)
		}
		return notice
	}

	t.Run("not without the confirmation", func(t *testing.T) {
		w := seeded(t, describing)

		refused := postForm(w.handler, deleteDescriptions, url.Values{}, w.cookie)

		if refused.Code != http.StatusBadRequest || !left(w) {
			t.Errorf("returned %d, and anything left is %v", refused.Code, left(w))
		}
		wantAll(t, sentences(refused.Body.String()), "Nothing was deleted: tick the box that confirms it first.")
	})

	t.Run("not without a session", func(t *testing.T) {
		w := seeded(t, describing)

		refused := postForm(w.handler, deleteDescriptions, url.Values{"confirm": {"1"}}, nil)

		if refused.Code != http.StatusUnauthorized || !left(w) {
			t.Errorf("returned %d, and anything left is %v", refused.Code, left(w))
		}
	})

	t.Run("with an address", func(t *testing.T) {
		w := seeded(t, describing)
		page := w.page("/settings")
		wantAll(t, page, `name="confirm" value="1" required form="delete-descriptions"`)
		wantAll(t, sentences(page), "empty the address and restart first to keep them away")
		if !outsideTheSettingsForm(page, "delete-descriptions") {
			t.Error("the delete button belongs to the settings form, where Enter could press it")
		}

		wantAll(t, noticeAfterDeleting(w), "All descriptions are deleted. gpb writes them again")
		wantAll(t, sentences(w.page("/settings")), "0 of 1 backed-up files described.")
	})

	t.Run("switched off, while some are stored", func(t *testing.T) {
		w := seeded(t)
		wantAll(t, w.page("/settings"), "Delete all descriptions")

		wantAll(t, noticeAfterDeleting(w), "All descriptions are deleted. gpb writes none until")
		wantNone(t, w.page("/settings"), "Delete all descriptions")
	})
}
