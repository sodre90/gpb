package config

import (
	"os"
	"strings"
	"testing"
)

func TestPhotoSearchAndFacesAreOffUntilAnAddressIsSet(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("loading: %v", err)
	}
	if cfg.Search.Enabled() || cfg.Faces.Enabled() {
		t.Fatalf("a fresh install has search=%v faces=%v on", cfg.Search.Enabled(), cfg.Faces.Enabled())
	}
	if cfg.Search.Model != "embeddinggemma-2" || cfg.Faces.Model != "buffalo_l" {
		t.Errorf("default models are %q and %q", cfg.Search.Model, cfg.Faces.Model)
	}
}

func TestAnAddressAloneKeepsTheDefaultModel(t *testing.T) {
	dir := t.TempDir()
	written := "[search]\nurl = \"http://search:8102/v1/\"\napi_key = \"k\"\n[faces]\nurl = \"https://faces:3003/\"\n"
	if err := os.WriteFile(Path(dir), []byte(written), 0o600); err != nil {
		t.Fatalf("writing the config: %v", err)
	}

	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("loading: %v", err)
	}
	if got := cfg.Search.BaseURL(); got != "http://search:8102" {
		t.Errorf("search base address is %q", got)
	}
	if got := cfg.Faces.BaseURL(); got != "https://faces:3003" {
		t.Errorf("faces base address is %q", got)
	}
	if cfg.Search.Model != "embeddinggemma-2" || cfg.Search.APIKey != "k" {
		t.Errorf("search settings read as %+v", cfg.Search.Model)
	}
}

func TestAServiceAddressMustBeHTTPAndKeepsItsPasswordToItself(t *testing.T) {
	for _, address := range []string{"gpb-search:8102", "ftp://search", "tcp://user:hunter2@search", "http://", "http://user:hunter2@%zz"} {
		cfg := Defaults()
		cfg.Search.URL = address
		err := cfg.Validate()
		if err == nil {
			t.Errorf("search.url %q was accepted", address)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the complaint quotes the password: %v", err)
		}

		cfg = Defaults()
		cfg.Faces.URL = address
		if cfg.Validate() == nil {
			t.Errorf("faces.url %q was accepted", address)
		}
	}
}

func TestAServiceWithAnAddressNeedsAModel(t *testing.T) {
	cfg := Defaults()
	cfg.Faces.URL, cfg.Faces.Model = "http://faces:3003", " "
	if cfg.Validate() == nil {
		t.Error("an empty faces.model was accepted beside an address")
	}
}
