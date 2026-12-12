package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"velvet/internal/acf"
)

// writeContext emits the active protocol request for a saved chat, excluding
// anything that would require provider I/O or a new compaction summary.
func writeContext(out io.Writer, path, dir string, cfg config) error {
	active := cfg.index(cfg.Active)
	if active < 0 {
		return errors.New("select an active connection in config.toml")
	}
	profile := cfg.Connections[active]
	model := profile.Model
	if profile.Type == "chatgpt" {
		// OAuth stores the selected model separately. Read only that field so
		// export does not resolve or refresh credentials.
		data, err := os.ReadFile(filepath.Join(dir, "oauth.json"))
		if err != nil {
			return err
		}
		var saved struct{ Model string }
		if err := json.Unmarshal(data, &saved); err != nil {
			return err
		}
		model = saved.Model
	}
	if model == "" {
		return fmt.Errorf("select a model for connection %q", profile.Name)
	}

	s, err := loadSession(path, acf.ReadActive)
	if err != nil {
		return err
	}
	defer s.file.Close()
	input, err := s.inputFor()
	if err != nil {
		return err
	}
	instructions, err := chatInstructions(s.projectDir(), s.file.SystemPromptOverride(), s.file.ConversationRules())
	if err != nil {
		return err
	}
	fields := chatRequest(model, instructions, profile.ReasoningEffort[model])
	window := s.compactWindow()
	// Only a local override can constrain a strictly offline projection.
	// With no override, the shared builder still applies the saved summary.
	payload, _, err := assembleChatRequest(context.Background(), modelAdapter(profile.Type, "", ""), fields, input, &window, nil, profile.MaxInputTokens[model], false)
	if err != nil {
		return err
	}
	_, err = out.Write(payload)
	return err
}
