package i18n

import (
	"regexp"
	"slices"
	"testing"
)

// TestCatalogs checks translation coverage and placeholder compatibility against the English catalog.
func TestCatalogs(t *testing.T) {
	placeholders := regexp.MustCompile(`%[sd]`)
	english := catalogs["en"]
	for _, lang := range []Language{"ru", "th"} {
		translated := catalogs[lang]
		if len(translated) != len(english) {
			t.Fatalf("%s has %d entries, want %d", lang, len(translated), len(english))
		}
		for key, source := range english {
			text := translated[key]
			if text == "" || !slices.Equal(placeholders.FindAllString(source, -1), placeholders.FindAllString(text, -1)) {
				t.Errorf("%s: missing or incompatible translation for %s", lang, key)
			}
		}
	}
	if Language("").T("chat_folder", "~/project") != "chat folder: ~/project" {
		t.Fatal("missing English default")
	}
}
