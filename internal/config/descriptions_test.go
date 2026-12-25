package config

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestDescriptionsAreOffByDefaultAndKeepTheirDefaultsWhenTurnedOn(t *testing.T) {
	cfg, err := loadFrom(t, "[descriptions]\nurl = \"http://models.example:8000/v1/\"\n")
	if err != nil {
		t.Fatal(err)
	}

	want := Descriptions{URL: "http://models.example:8000/v1/", Model: "mistral-5-nano", Language: "English",
		From: "23:00", Until: "07:00", Wake: true}
	if cfg.Descriptions != want || !cfg.Descriptions.Enabled() {
		t.Errorf("loaded %+v", cfg.Descriptions)
	}
	if got := cfg.Descriptions.BaseURL(); got != "http://models.example:8000" {
		t.Errorf("base address %q", got)
	}
	if Defaults().Descriptions.Enabled() {
		t.Error("on by default")
	}
}

func TestDescriptionSettingsSurviveTheRoundTrip(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Descriptions = Descriptions{URL: "https://models.example", Model: "seer", APIKey: "a key", Language: "magyar"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Load(cfg.DataDir())

	if err != nil || reloaded.Descriptions != cfg.Descriptions {
		t.Errorf("reloaded %+v %v", reloaded.Descriptions, err)
	}
}

func TestDescriptionSettingsThatCannotBeUsedAreRefused(t *testing.T) {
	usable := Descriptions{URL: "http://models.example:8000", Model: "seer", Language: "English",
		From: "23:00", Until: "07:00"}
	for name, test := range map[string]struct {
		change func(*Descriptions)
		usable bool
	}{
		"as they are":          {func(*Descriptions) {}, true},
		"off, whatever else":   {func(d *Descriptions) { *d = Descriptions{From: "nonsense"} }, true},
		"any time":             {func(d *Descriptions) { d.From, d.Until = "", "" }, true},
		"within one day":       {func(d *Descriptions) { d.From, d.Until = "09:00", "17:30" }, true},
		"the longest language": {func(d *Descriptions) { d.Language = strings.Repeat("é", 60) }, true},
		"not an address":       {func(d *Descriptions) { d.URL = "models.example" }, false},
		"no model":             {func(d *Descriptions) { d.Model = " " }, false},
		"no language":          {func(d *Descriptions) { d.Language = " " }, false},
		"too long a language":  {func(d *Descriptions) { d.Language = strings.Repeat("é", 61) }, false},
		"two lines":            {func(d *Descriptions) { d.Language = "English\nand then some" }, false},
		"only a beginning":     {func(d *Descriptions) { d.Until = "" }, false},
		"only an end":          {func(d *Descriptions) { d.From = "" }, false},
		"not a time":           {func(d *Descriptions) { d.From = "25:00" }, false},
		"the same time twice":  {func(d *Descriptions) { d.Until = "23:00" }, false},
	} {
		cfg := Defaults()
		cfg.Descriptions = usable
		test.change(&cfg.Descriptions)
		if err := cfg.Validate(); (err == nil) != test.usable {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func hoursOf(t *testing.T, from, until string) Hours {
	t.Helper()
	hours, err := Descriptions{From: from, Until: until}.Hours()
	if err != nil {
		t.Fatal(err)
	}
	return hours
}

func TestWhetherAMomentIsInTheHoursAndWhenTheyBeginNext(t *testing.T) {
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 6, day, hour, minute, 0, 0, time.UTC) }
	for _, test := range []struct {
		from, until string
		moment      time.Time
		contains    bool
		next        time.Time
	}{
		{"23:00", "07:00", at(2, 22, 59), false, at(2, 23, 0)},
		{"23:00", "07:00", at(2, 23, 0), true, at(3, 23, 0)},
		{"23:00", "07:00", at(3, 0, 0), true, at(3, 23, 0)},
		{"23:00", "07:00", at(3, 6, 59), true, at(3, 23, 0)},
		{"23:00", "07:00", at(3, 7, 0), false, at(3, 23, 0)},
		{"09:00", "17:00", at(2, 8, 0), false, at(2, 9, 0)},
		{"09:00", "17:00", at(2, 12, 0), true, at(3, 9, 0)},
		{"09:00", "17:00", at(2, 17, 0), false, at(3, 9, 0)},
		{"", "", at(2, 4, 0), true, time.Time{}},
	} {
		hours := hoursOf(t, test.from, test.until)
		if got := hours.Contains(test.moment); got != test.contains {
			t.Errorf("%s to %s at %v: contains %v", test.from, test.until, test.moment, got)
		}
		if got := hours.NextStart(test.moment); !got.Equal(test.next) {
			t.Errorf("%s to %s at %v: next %v", test.from, test.until, test.moment, got)
		}
		if hours.AtAnyTime() != (test.from == "") {
			t.Errorf("%s to %s: at any time %v", test.from, test.until, hours.AtAnyTime())
		}
	}
}

// Which of two moments time.Date picks on these nights is not promised, so what is checked is that
// the two questions agree, minute by minute, and that the hours begin once a day.
func TestTheHoursHoldOnTheNightsTheClockIsChanged(t *testing.T) {
	budapest, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]time.Time{
		"put forward": time.Date(2026, 3, 29, 0, 0, 0, 0, budapest),
		"put back":    time.Date(2026, 10, 25, 0, 0, 0, 0, budapest),
	}
	for _, window := range [][2]string{
		{"23:00", "07:00"}, {"02:00", "04:00"}, {"02:30", "03:00"}, {"01:00", "02:30"},
	} {
		hours := hoursOf(t, window[0], window[1])
		for name, night := range changes {
			from, until := night.AddDate(0, 0, -2), night.AddDate(0, 0, 3)
			var begins []time.Time
			for moment := from; moment.Before(until); moment = moment.Add(time.Minute) {
				if hours.Contains(moment) && !hours.Contains(moment.Add(-time.Minute)) {
					begins = append(begins, moment)
				}
			}
			days := map[int]int{}
			for _, begin := range begins {
				days[begin.Day()]++
			}
			for day, times := range days {
				if times != 1 {
					t.Errorf("%v, %s: they begin %d times on day %d", window, name, times, day)
				}
			}
			if len(begins) < 4 {
				t.Errorf("%v, %s: they begin only at %v", window, name, begins)
			}
			upcoming := begins
			for moment := from; len(upcoming) > 0; moment = moment.Add(time.Minute) {
				if !moment.Before(upcoming[0]) {
					upcoming = upcoming[1:]
					continue
				}
				if next := hours.NextStart(moment); !next.Equal(upcoming[0]) {
					t.Errorf("%v, %s: at %v next %v, they begin at %v", window, name, moment, next, upcoming[0])
					break
				}
			}
		}
	}
}
