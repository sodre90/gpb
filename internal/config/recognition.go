package config

import (
	"fmt"
	"net/url"
	"strings"
)

// Search is the embeddings server that finds photographs by what a phrase says is in them. As with
// MQTT there is no separate enabled flag: an empty URL turns it off.
type Search struct {
	URL    string `toml:"url"`
	Model  string `toml:"model"`
	APIKey string `toml:"api_key"`
}

// Faces is the machine-learning server that finds the faces in a photograph. gpb connects to it by
// address and ships none of its models, which are licensed for non-commercial use only.
type Faces struct {
	URL   string `toml:"url"`
	Model string `toml:"model"`
}

func (s Search) Enabled() bool { return strings.TrimSpace(s.URL) != "" }

func (f Faces) Enabled() bool { return strings.TrimSpace(f.URL) != "" }

// BaseURL is the address without the trailing / or /v1 that a server's own documentation is as
// likely to print as to leave off.
func (s Search) BaseURL() string {
	return strings.TrimSuffix(withoutTrailingSlashes(s.URL), "/v1")
}

func (f Faces) BaseURL() string { return withoutTrailingSlashes(f.URL) }

func withoutTrailingSlashes(address string) string {
	return strings.TrimRight(strings.TrimSpace(address), "/")
}

func (s Search) validate() error {
	if !s.Enabled() {
		return nil
	}
	return validateService("search", s.BaseURL(), s.Model)
}

func (f Faces) validate() error {
	if !f.Enabled() {
		return nil
	}
	return validateService("faces", f.BaseURL(), f.Model)
}

// validateService never quotes the address it refuses, because an address may carry a password.
func validateService(section, address, model string) error {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return fmt.Errorf("%s.url is not an http or https address such as http://gpb-%s:8000", section, section)
	}
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("%s.model cannot be empty while %s.url is set", section, section)
	}
	return nil
}
