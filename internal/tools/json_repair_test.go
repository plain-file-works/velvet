package tools

import "testing"

// TestRepairArguments covers the quoting, truncation and fallback cases used
// for completed tool calls upstream, plus the local tool registry boundary.
func TestRepairArguments(t *testing.T) {
	for _, test := range []struct {
		name, tool, input, want string
	}{
		{"close complete containers", "run_commands", "{\"commands\":[\"ls\"", "{\"commands\":[\"ls\"]}"},
		{"leave a cut off string", "run_commands", "{\"commands\":[\"npm install", "{\"commands\":[\"npm install"},
		{"leave a cut off single quoted string", "run_commands", "{'commands':['partial", "{'commands':['partial"},
		{"single quotes", "run_commands", "{'commands':['ls']}", "{\"commands\":[\"ls\"]}"},
		{"single quotes with a double quote", "run_commands", "{'commands':['grep \" foo']}", "{\"commands\":[\"grep \\\" foo\"]}"},
		{"trailing comma", "editor", "{\"path\":\"test\",}", "{\"path\":\"test\"}"},
		{"bare command", "run_commands", "{\"commands\": find project -name \"notes.md\" | head -20}", "{\"commands\":\"find project -name \\\"notes.md\\\" | head -20\"}"},
		{"bare command with unbalanced quote", "run_commands", "{\"commands\": grep -c \" file.txt}", "{\"commands\":\"grep -c \\\" file.txt\"}"},
		{"bare command with both quote types", "run_commands", "{\"commands\": echo 'it\"s fine'}", "{\"commands\":\"echo 'it\\\"s fine'\"}"},
		{"python true", "editor", "{\"flag\": True}", "{\"flag\":true}"},
		{"python null", "editor", "{\"flag\": None}", "{\"flag\":null}"},
		{"bare newline", "editor", "{\"new_text\":\"first\nsecond\"}", "{\"new_text\":\"first\\nsecond\"}"},
		{"valid JSON with mismatched schema", "run_commands", " {\"commands\": \"ls\"} ", " {\"commands\": \"ls\"} "},
		{"unknown tool", "unregistered", "{\"commands\":[\"ls\"", "{\"commands\":[\"ls\""},
		{"unrepairable text", "run_commands", "run ls for me", "run ls for me"},
	} {
		// Each case checks the argument string that the approval dialog would receive.
		t.Run(test.name, func(t *testing.T) {
			if got := RepairArguments(test.tool, test.input); got != test.want {
				t.Fatalf("repaired input = %q, want %q", got, test.want)
			}
		})
	}
}
