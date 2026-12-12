package app

import (
	"slices"

	"velvet/internal/tui"
	"velvet/internal/tui/i18n"
)

// reasoningEfforts follows the Cline settings menu using the Responses API values.
// The empty first entry is Default, which omits the wire parameter.
var reasoningEfforts = []string{"", "none", "low", "medium", "high", "xhigh"}

// reasoningLabel presents a stored API effort using the interface language.
func reasoningLabel(lang i18n.Language, effort string) string {
	if effort == "" {
		effort = "default"
	}
	return lang.T("reasoning_" + effort)
}

// reasoningPicker shows the same localized choices for each model. It opens
// directly with the current effort selected.
func (m *ui) reasoningPicker() *tui.Picker {
	choices := make([]string, len(reasoningEfforts))
	for i, effort := range reasoningEfforts {
		choices[i] = reasoningLabel(m.Lang, effort)
	}
	current := m.profile.ReasoningEffort[m.model]
	return &tui.Picker{Lang: m.Lang, Title: m.Lang.T("settings") + " / " + m.Lang.T("reasoning_effort"),
		Choices: choices, Index: max(0, slices.Index(reasoningEfforts, current))}
}

// changeReasoning saves the selected effort after confirmation. Cancelling the
// picker leaves the current chat and configuration as they were.
func (m *ui) changeReasoning(path string) error {
	index, err := choose(m.reasoningPicker())
	if err != nil {
		return err
	}
	return m.saveReasoning(path, reasoningEfforts[index])
}

// saveReasoning updates the active connection's model preference only after the
// atomic config write succeeds. Empty effort removes that model's override.
func (m *ui) saveReasoning(path, effort string) error {
	// Update just this model's reasoning effort and preserve other preferences.
	profile, err := updateConnection(path, m.mode, func(c *connectionConfig) {
		c.ReasoningEffort = setModelOverride(c.ReasoningEffort, m.model, effort)
	})
	if err != nil {
		return err
	}
	m.applyModelPreferences(profile)
	m.status = ""
	return nil
}
