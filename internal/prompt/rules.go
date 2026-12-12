package prompt

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// LoadRules renders global, conversation and workspace instructions in that order.
// Empty instructions omit their heading. Read errors retain the path for the caller.
func LoadRules(homeDir, workingDir, conversationRules string) (string, error) {
	var globalPath string
	// An unavailable home directory still allows project-local instructions.
	if homeDir != "" {
		globalPath = filepath.Join(homeDir, ".agents", "AGENTS.md")
	}
	sources := []struct{ path, heading, text string }{
		{path: globalPath, heading: "Global AGENTS.md"},
		{heading: "Conversation AGENTS.md", text: conversationRules},
		{path: filepath.Join(workingDir, "AGENTS.md"), heading: "Workspace AGENTS.md"},
	}
	var sections []string
	for _, source := range sources {
		if source.path != "" {
			data, err := os.ReadFile(source.path)
			// Filesystem sources are optional. The conversation text comes from the archive.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			source.text = string(data)
		}
		if body := strings.TrimSpace(source.text); body != "" {
			sections = append(sections, "## "+source.heading+"\n"+body)
		}
	}
	// Omit the outer heading too when neither source contributes instructions.
	if len(sections) == 0 {
		return "", nil
	}
	return "# Rules\n" + strings.Join(sections, "\n\n"), nil
}
