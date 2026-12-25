package config

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const languageLimit = 60

// Descriptions is the chat server that writes a few sentences about each backed-up picture. As
// with search, an empty URL turns it off.
type Descriptions struct {
	URL      string `toml:"url"`
	Model    string `toml:"model"`
	APIKey   string `toml:"api_key"`
	Language string `toml:"language"`
	// From and Until are the local times of day between which pictures are sent. Both empty is at
	// any time.
	From  string `toml:"from"`
	Until string `toml:"until"`
	// Wake lets gpb wake a server that sleeps.
	Wake bool `toml:"wake"`
}

func (d Descriptions) Enabled() bool { return strings.TrimSpace(d.URL) != "" }

// BaseURL is the address without a trailing / or /v1, as for search.
func (d Descriptions) BaseURL() string {
	return strings.TrimSuffix(withoutTrailingSlashes(d.URL), "/v1")
}

func (d Descriptions) validate() error {
	if !d.Enabled() {
		return nil
	}
	if err := validateService("descriptions", d.BaseURL(), d.Model); err != nil {
		return err
	}
	switch language := strings.TrimSpace(d.Language); {
	case language == "":
		return errors.New("descriptions.language cannot be empty while descriptions.url is set")
	case utf8.RuneCountInString(language) > languageLimit:
		return fmt.Errorf("descriptions.language can be at most %d characters", languageLimit)
	case strings.ContainsFunc(language, unicode.IsControl):
		return errors.New("descriptions.language must be a single line")
	}
	_, err := d.Hours()
	return err
}

// Hours is the part of each day, by the local clock, in which pictures are sent to be described.
// The zero value is the whole day.
type Hours struct {
	bounded     bool
	from, until timeOfDay
}

type timeOfDay struct{ hour, minute int }

func (t timeOfDay) before(other timeOfDay) bool {
	return t.hour < other.hour || (t.hour == other.hour && t.minute < other.minute)
}

func parseTimeOfDay(text string) (timeOfDay, error) {
	parsed, err := time.Parse("15:04", text)
	if err != nil {
		return timeOfDay{}, err
	}
	return timeOfDay{parsed.Hour(), parsed.Minute()}, nil
}

// Hours is what From and Until say.
func (d Descriptions) Hours() (Hours, error) {
	if d.From == "" && d.Until == "" {
		return Hours{}, nil
	}
	from, fromErr := parseTimeOfDay(d.From)
	until, untilErr := parseTimeOfDay(d.Until)
	switch {
	case fromErr != nil || untilErr != nil:
		return Hours{}, errors.New("descriptions.from and descriptions.until must both be HH:MM, or both be empty")
	case from == until:
		return Hours{}, errors.New("descriptions.from and descriptions.until cannot be the same time; leave both empty for any time")
	}
	return Hours{bounded: true, from: from, until: until}, nil
}

// AtAnyTime reports whether there are no hours to keep.
func (h Hours) AtAnyTime() bool { return !h.bounded }

// Contains reports whether the moment lies in the hours.
func (h Hours) Contains(moment time.Time) bool {
	if !h.bounded {
		return true
	}
	for _, daysBefore := range []int{1, 0} {
		start, end := h.stretchBeginning(moment, -daysBefore)
		if !moment.Before(start) && moment.Before(end) {
			return true
		}
	}
	return false
}

// NextStart is the first time after the moment at which the hours begin, and zero when there are
// no hours.
func (h Hours) NextStart(after time.Time) time.Time {
	if !h.bounded {
		return time.Time{}
	}
	for days := 0; ; days++ {
		if start, end := h.stretchBeginning(after, days); start.After(after) && start.Before(end) {
			return start
		}
	}
}

// stretchBeginning is the hours that begin so many days after the moment's own date. Its two ends
// are wherever time.Date puts them, so that Contains and NextStart agree on the nights the clock is
// put forward or back; a stretch may come out empty on the night it is put forward.
func (h Hours) stretchBeginning(moment time.Time, days int) (start, end time.Time) {
	year, month, day := moment.Date()
	on := func(day int, at timeOfDay) time.Time {
		return time.Date(year, month, day, at.hour, at.minute, 0, 0, moment.Location())
	}
	endDay := day + days
	if h.until.before(h.from) {
		endDay++
	}
	return on(day+days, h.from), on(endDay, h.until)
}
