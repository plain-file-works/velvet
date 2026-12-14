package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"velvet/internal/acf"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// toolProgress tracks consecutive calls and failed batches within one run.
// A new prompt or explicit retry starts fresh, independent of archived history.
type toolProgress struct {
	last                         acf.Function
	repeats, failures, iteration int
}

// observe checks each call in order, then counts failures once for the entire batch.
// Return model notices and at most one decision for the completed batch.
func (p *toolProgress) observe(done completedTools) (notices []string, reason string) {
	p.iteration++
	var failures []string
	for i, call := range done.batch.calls {
		fn := call.Function
		// Re-encoding sorts nested object keys without changing array order.
		// Keep malformed arguments verbatim so unrelated parse failures stay distinct.
		var args any
		if json.Unmarshal([]byte(fn.Arguments), &args) == nil {
			fn.Arguments = string(raw(args))
		}
		if fn != p.last {
			p.last, p.repeats = fn, 0
		}
		p.repeats++
		// Warn once on the third identical call. From the fifth onward, a
		// successful tool can still be stuck repeating the same action.
		switch {
		case p.repeats == 3:
			notices = append(notices, fmt.Sprintf("Detected %d consecutive identical calls to `%s`; consider trying a different approach.", p.repeats, fn.Name))
		case p.repeats >= 5:
			reason = fmt.Sprintf("Detected %d consecutive identical calls to `%s`; stopping to avoid a loop.", p.repeats, fn.Name)
		}
		if r := done.results[i]; r.Failed {
			failures = append(failures, "["+fn.Name+"] "+r.Text)
		}
	}
	// Any successful tool breaks the failure streak, even in a mixed batch.
	if len(failures) < len(done.results) {
		p.failures = 0
	} else {
		p.failures++
		// The CLI asks after three consecutive unproductive batches. A repeated
		// call already supplies a more specific reason for the same decision.
		if p.failures >= 3 && reason == "" {
			reason = fmt.Sprintf("%d tool call(s) failed: %s", len(failures), strings.Join(failures, "; "))
		}
	}
	return notices, reason
}

// reviewProgress lets interactive users redirect a stalled run. Full access
// stops unattended work instead of silently authorizing further repetitions.
func (m *ui) reviewProgress(reason string) tea.Cmd {
	if m.approvals == approveAll {
		return m.resolveProgress(reason, "")
	}
	m.question = &questionScreen{reason: reason, Question: tui.Question{
		Lang: m.Lang, Prompt: m.Lang.T("tool_progress", reason),
		Options: []string{m.Lang.T("try_different"), m.Lang.T("stop_run")},
	}}
	return nil
}

// resolveProgress records the decision as a user message, so reopening the
// archive reproduces the same guidance. Only a new call breaks a repeat streak.
func (m *ui) resolveProgress(reason, answer string) tea.Cmd {
	answer = strings.TrimSpace(answer)
	var text string
	stop := answer == "" || answer == m.Lang.T("stop_run")
	switch strings.ToLower(answer) {
	case "2", "stop this run", "stop", "n", "no":
		stop = true
	case "1", "try a different approach":
		answer = m.Lang.T("try_different")
	}
	if stop {
		decision := "stopped after mistake_limit_reached prompt"
		if m.approvals == approveAll {
			decision = "max consecutive mistakes reached (3) in yolo mode"
		}
		text = fmt.Sprintf("Stopped after 3/3 consecutive mistakes (tool_execution_failed) at iteration %d. Error: %s Decision: %s Session state was preserved. Send a new prompt to resume from the latest state.", m.progress.iteration, reason, decision)
	} else if answer == m.Lang.T("try_different") {
		text = "mistake_limit_reached: retry with a different approach, validate tool parameters before calls, and avoid repeating failed steps."
	} else {
		text = "mistake_limit_reached: " + answer
	}
	if err := m.s.userMessage(text, nil); err != nil {
		m.fatal = err
		return tea.Quit
	}
	if stop {
		m.status = m.Lang.T("stopped")
		return nil
	}
	m.progress.failures = 0
	return m.send(true)
}
