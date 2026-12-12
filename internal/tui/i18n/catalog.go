// Package i18n provides the terminal interface's embedded translations.
package i18n

import (
	"embed"
	"fmt"

	"github.com/pelletier/go-toml/v2"
)

//go:embed locales/*.toml
var files embed.FS

// Language identifies an embedded UI translation. Its zero value selects English.
type Language string

var catalogs = map[Language]map[string]string{}

// init loads the embedded catalogs once so rendering uses in-memory lookups.
func init() {
	for _, code := range []Language{"en", "ru", "th"} {
		data, err := files.ReadFile("locales/" + string(code) + ".toml")
		if err != nil {
			panic(err)
		}
		var catalog map[string]string
		if err = toml.Unmarshal(data, &catalog); err != nil {
			panic(err)
		}
		catalogs[code] = catalog
	}
}

// T falls back to English for an unset language or a missing translation.
func (l Language) T(key string, args ...any) string {
	text := catalogs[l][key]
	if text == "" {
		text = catalogs["en"][key]
	}
	if len(args) > 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}
