package app

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/pelletier/go-toml/v2"
	"slices"
	"strings"
	"testing"
	"velvet/internal/acf"
)

// TestAutoApproveSettings checks that category changes survive saving and control which batches require review.
func TestAutoApproveSettings(t *testing.T) {
	var cfg config
	screen := newApprovalSettings(cfg)
	// key sends a terminal key to the settings picker as the user would.
	key := func(k tea.KeyType) { screen.Update(tea.KeyMsg{Type: k}) }
	key(tea.KeyDown)
	key(tea.KeyEnter)
	if screen.Confirmed || len(screen.Choices) != 8 {
		t.Fatal("auto categories did not expand")
	}
	for _, i := range []int{2, 3, 6} {
		screen.Index = i
		key(tea.KeySpace)
	}
	cfg.Approvals, cfg.AutoApprove = screen.mode, screen.allowed
	data, err := toml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var loaded config
	if err = toml.Unmarshal(data, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.AutoApprove == nil || len(*loaded.AutoApprove) != 0 {
		t.Fatalf("explicit empty selection lost: %s", data)
	}
	// call constructs a batch of named tools for the approval policy checks.
	call := func(name string) acf.ToolCall { return acf.ToolCall{Function: acf.Function{Name: name}} }
	if !loaded.Approvals.needsReview([]acf.ToolCall{call("read_files")}, loaded.AutoApprove) {
		t.Fatal("empty selection permitted a read")
	}
	screen = newApprovalSettings(loaded)
	screen.Index = 4
	key(tea.KeySpace)
	if len(*loaded.AutoApprove) != 0 {
		t.Fatal("unsaved action mutated saved choices")
	}
	edits := []acf.ToolCall{call("editor"), call("apply_patch")}
	if screen.mode.needsReview(edits, screen.allowed) || !screen.mode.needsReview(append(edits, call("run_commands")), screen.allowed) {
		t.Fatal("incorrect mixed batch policy")
	}
	screen.Index = len(screen.Choices) - 1
	key(tea.KeySpace)
	screen.Index = 1
	key(tea.KeyEnter)
	if !slices.Equal(*screen.allowed, []string{"editor", "apply_patch"}) {
		t.Fatal("switching modes lost choices")
	}
	key(tea.KeyEnter)
	if !screen.Confirmed {
		t.Fatal("Enter did not confirm")
	}
}

// TestAutoApproveNoteKeepsRowsInPlace checks that showing the shell warning leaves the picker rows stationary.
func TestAutoApproveNoteKeepsRowsInPlace(t *testing.T) {
	p := newApprovalSettings(config{Approvals: approveByPolicy, Language: "ru"})
	p.Width, p.Height = 80, 24
	var baseline []string
	for _, index := range []int{4, 5, 6} {
		p.Index = index
		rows := strings.Split(ansi.Strip(p.View()), "\n")
		if len(rows) != p.Height {
			t.Fatalf("unexpected height: %d", len(rows))
		}
		note := strings.TrimSpace(rows[len(rows)-2])
		if (index == 5 && note != p.Lang.T("allow_shell_note")) || (index != 5 && note != "") {
			t.Fatalf("unexpected note: %q", note)
		}
		rows[len(rows)-2] = ""
		for i, row := range rows {
			rows[i] = strings.TrimSpace(strings.TrimPrefix(row, "›"))
		}
		if baseline != nil && !slices.Equal(rows, baseline) {
			t.Fatal("menu rows moved with the hint")
		}
		baseline = rows
	}
}
