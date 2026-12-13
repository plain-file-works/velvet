package app

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// writeSettingsFixture seeds an isolated config before the test opens or changes it.
func writeSettingsFixture(t *testing.T, path string, cfg config) {
	t.Helper()
	b, err := toml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestSettingsUpdatesPreserveOtherWindows checks concurrent edits and refreshes
// an already open chat without switching its current connection or model.
func TestSettingsUpdatesPreserveOtherWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	initial := config{Approvals: approveAll, Active: "Local", Connections: []connectionConfig{
		{Name: "Local", Type: "responses", Model: "default"},
		{Name: "Proxy", Type: "responses"},
	}}
	writeSettingsFixture(t, path, initial)
	chat := ui{mode: "Local", model: "current", profile: initial.Connections[0]}
	if _, err := chat.reloadSettings(path); err != nil {
		t.Fatal(err)
	}

	// Each window edits a distinct setting while the open chat holds its old approvals.
	var edits sync.WaitGroup
	edits.Go(func() {
		if err := updateConfig(path, func(cfg *config) error {
			cfg.Approvals = ""
			cfg.Active = "Proxy"
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	edits.Go(func() {
		if err := updateConfig(path, func(cfg *config) error {
			cfg.Language = "ru"
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	edits.Wait()
	if err := chat.saveContextLimit(path, 32000); err != nil {
		t.Fatal(err)
	}
	saved, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Approvals != "" || saved.Language != "ru" || saved.Active != "Proxy" ||
		saved.Connections[0].MaxInputTokens["current"] != 32000 {
		t.Fatal("an edit overwrote another window's settings")
	}
	if chat.approvals != approveAll {
		t.Fatal("the open chat changed permissions before reloading settings")
	}
	menu, err := chat.reloadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if chat.approvals != "" || chat.Lang != "ru" || menu.Active != "Local" || chat.mode != "Local" || chat.model != "current" {
		t.Fatal("opening settings did not refresh preferences while preserving the live connection and model")
	}
}

// TestPortableConfig verifies that only an adjacent file overrides XDG settings,
// even when that file is invalid and cannot be used to start a chat.
func TestPortableConfig(t *testing.T) {
	dir := t.TempDir()
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	exe := filepath.Join(dir, "velvet.exe")
	if err := os.WriteFile(exe, nil, 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := configDir(exe); err != nil || got != filepath.Join(base, "velvet") {
		t.Fatalf("XDG directory = %q, error = %v", got, err)
	}

	// A malformed portable file must surface its error instead of switching accounts.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := configDir(exe)
	if err != nil || got == filepath.Join(base, "velvet") {
		t.Fatalf("portable directory = %q, error = %v", got, err)
	}
	if _, err := readConfig(filepath.Join(got, "config.toml")); err == nil {
		t.Fatal("expected invalid portable config to fail")
	}
}

// TestInlineAPIKey checks that a settings edit preserves the configured credential.
func TestInlineAPIKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	const data = `[[connections]]
name = "Test"
type = "responses"
base_url = "https://example.com/v1"
model = "test"
api_key = "fixture"
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveActiveConnection(path, "Test"); err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := cfg.Connections[0].connection(dir)
	if err != nil || key != "fixture" {
		t.Fatalf("inline key did not survive a settings edit: %v", err)
	}
}

// TestExclusiveKeySources covers every pair and the three-way conflict before any credential lookup.
func TestExclusiveKeySources(t *testing.T) {
	for _, c := range []connectionConfig{
		{APIKey: "fixture", KeyEnv: "TEST_KEY"},
		{APIKey: "fixture", KeyFile: "local.key"},
		{KeyEnv: "TEST_KEY", KeyFile: "local.key"},
		{APIKey: "fixture", KeyEnv: "TEST_KEY", KeyFile: "local.key"},
	} {
		c.Name, c.Type = "Test", "chat-completions"
		cfg := config{Connections: []connectionConfig{c}}
		if cfg.validate() == nil {
			t.Fatal("accepted multiple API key sources")
		}
	}
}
