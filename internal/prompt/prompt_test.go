package prompt

import (
	"strings"
	"testing"
	"time"
)

// TestBuildRules checks the placement of the rules block and the spacing around it.
func TestBuildRules(t *testing.T) {
	date := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	base := Build("/project", "linux", date, "")
	if strings.Contains(base, "{{") || !strings.Contains(base, "Date: 12/8/2026") || strings.Contains(base, "# Rules") {
		t.Fatal("incorrect template expansion without rules")
	}
	const rules = "# Rules\n## Conversation AGENTS.md\nFollow the conversation fixture."
	if got := Build("/project", "linux", date, rules); got != base+"\n\n"+rules {
		t.Fatal("rules did not replace the placeholder with the expected spacing")
	}
}
