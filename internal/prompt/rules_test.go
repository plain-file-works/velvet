package prompt

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestLoadRules checks the exact Cline-shaped block and distinguishes an
// optional missing source from an existing source that could not be read.
func TestLoadRules(t *testing.T) {
	homeDir, projectDir := t.TempDir(), t.TempDir()
	agentsDir := filepath.Join(homeDir, ".agents")
	if err := os.Mkdir(agentsDir, 0700); err != nil {
		t.Fatal(err)
	}
	globalPath := filepath.Join(agentsDir, "AGENTS.md")
	projectPath := filepath.Join(projectDir, "AGENTS.md")
	if rules, err := LoadRules(homeDir, projectDir, ""); err != nil || rules != "" {
		t.Fatalf("missing sources should omit the rules block: %q, %v", rules, err)
	}
	if err := os.WriteFile(globalPath, []byte("\n Shared instructions. \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(" \n\t"), 0600); err != nil {
		t.Fatal(err)
	}
	const globalRules = "# Rules\n## Global AGENTS.md\nShared instructions."
	if rules, err := LoadRules(homeDir, projectDir, "\t\n "); err != nil || rules != globalRules {
		t.Fatalf("blank conversation and workspace instructions should omit their sections: %q, %v", rules, err)
	}
	const conversation = "For this conversation only."
	const conversationSection = "## Conversation AGENTS.md\n" + conversation
	if rules, err := LoadRules("", t.TempDir(), conversation); err != nil || rules != "# Rules\n"+conversationSection {
		t.Fatalf("missing global and workspace files should omit their sections: %q, %v", rules, err)
	}
	if err := os.WriteFile(projectPath, []byte("# Build\n\nUse the project command.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want := globalRules + "\n\n" + conversationSection + "\n\n## Workspace AGENTS.md\n# Build\n\nUse the project command."
	if rules, err := LoadRules(homeDir, projectDir, " \n"+conversation+"\n "); err != nil || rules != want {
		t.Fatalf("wrong block for three sources: %q, %v", rules, err)
	}
	// A directory at the expected file path reliably fails even under a privileged user.
	unreadableProject := t.TempDir()
	unreadablePath := filepath.Join(unreadableProject, "AGENTS.md")
	if err := os.Mkdir(unreadablePath, 0700); err != nil {
		t.Fatal(err)
	}
	var pathErr *os.PathError
	if rules, err := LoadRules(homeDir, unreadableProject, ""); rules != "" || !errors.As(err, &pathErr) || pathErr.Path != unreadablePath {
		t.Fatalf("read failure should name the unreadable source: %q, %v", rules, err)
	}
}
