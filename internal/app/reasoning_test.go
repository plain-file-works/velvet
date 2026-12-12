package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// TestReasoningPicker verifies the fixed Cline options and the selection for
// a model with or without a saved effort, without a connection or catalog.
func TestReasoningPicker(t *testing.T) {
	for index, effort := range []string{"", "none", "low", "medium", "high", "xhigh"} {
		m := ui{Lang: "en", model: "test", profile: connectionConfig{
			ReasoningEffort: map[string]string{"test": effort},
		}}
		picker := m.reasoningPicker()
		if !slices.Equal(picker.Choices, []string{"Default", "None", "Low", "Medium", "High", "Xhigh"}) ||
			picker.Index != index {
			t.Fatalf("wrong choices or selection for %q: %v, index %d", effort, picker.Choices, picker.Index)
		}
	}
}

// TestReasoningPreference saves None, reads it as the configured API value,
// then clears just that model's override when the user returns to Default.
func TestReasoningPreference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := config{Active: "Local", Connections: []connectionConfig{
		{Name: "Local", Type: "responses", ReasoningEffort: map[string]string{"other": "low"}},
		{Name: "Proxy", Type: "responses", ReasoningEffort: map[string]string{"test": "high"}},
	}}
	writeSettingsFixture(t, path, cfg)
	m := ui{mode: "Local", model: "test", profile: cfg.Connections[0]}
	for _, effort := range []string{"none", ""} {
		if err := m.saveReasoning(path, effort); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var saved config
		if err := toml.Unmarshal(b, &saved); err != nil {
			t.Fatal(err)
		}
		if err := saved.validate(); err != nil {
			t.Fatal(err)
		}
		local := saved.Connections[0].ReasoningEffort
		if _, present := local["test"]; present != (effort != "") || local["test"] != effort ||
			local["other"] != "low" || saved.Connections[1].ReasoningEffort["test"] != "high" {
			t.Fatalf("reasoning preferences have the wrong scope: %+v", saved.Connections)
		}
		var body obj
		if err := json.Unmarshal(wireBody(t, chatRequest(m.model, "", m.contextState.profile.ReasoningEffort[m.model])), &body); err != nil {
			t.Fatal(err)
		}
		if effort != "" {
			if reasoning, ok := body["reasoning"].(obj); !ok || reasoning["effort"] != "none" {
				t.Fatal("None did not set the explicit API effort")
			}
		} else if _, present := body["reasoning"]; present {
			t.Fatal("Default sent explicit reasoning options")
		}
	}
}
