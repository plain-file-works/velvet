package app

import (
	"context"

	"velvet/internal/tools"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// questionScreen keeps a pending answer separate from the normal chat draft.
type questionScreen struct {
	tui.Question
	// A progress decision belongs to the UI, with no waiting tool worker.
	reason  string
	reply   chan tools.Result
	next    tea.Cmd
	pasting bool
}

// questionPaste ties a completed clipboard read to its originating question dialog.
type questionPaste struct {
	screen *questionScreen
	pasteResult
}

// interactiveBatch pauses the ordered worker at each question and hands control to Bubble Tea.
// The channel also delivers completion after cancellation, even if a question was in flight.
func interactiveBatch(ctx, dispatch context.Context, path string, batch *toolBatch) tea.Cmd {
	// Start the worker and expose its events through a Bubble Tea command.
	return func() tea.Msg {
		events := make(chan tea.Msg)
		// next waits for the next worker event without blocking the UI loop.
		next := func() tea.Msg { return <-events }
		// ask presents one question and waits for an explicit answer or for cancellation.
		ask := func(ctx context.Context, q tools.Question) tools.Result {
			screen := &questionScreen{Question: tui.Question{Prompt: q.Question, Options: q.Options}, reply: make(chan tools.Result, 1), next: next}
			select {
			case events <- screen:
			case <-ctx.Done():
				return tools.Result{}
			}
			select {
			case r := <-screen.reply:
				return r
			case <-ctx.Done():
				return tools.Result{}
			}
		}
		// Run the ordered batch and deliver its final results after any question handoffs.
		go func() {
			results := batch.run(tools.WithQuestionHandler(ctx, ask), dispatch, path)
			events <- completedTools{batch, results, false}
		}()
		return next()
	}
}

// questionKey submits only an explicit choice or typed answer. Paste events belong to their
// originating screen so a late clipboard read cannot attach an image to another question.
func (m *ui) questionKey(key tea.KeyMsg) tea.Cmd {
	q := m.question
	custom := len(q.Options)
	switch key.String() {
	case "ctrl+c", "esc":
		if q.reason != "" {
			m.question = nil
			return m.resolveProgress(q.reason, "")
		}
		if key.String() == "ctrl+c" {
			m.stopped = true
			m.cancel()
		}
		q.reply <- tools.Result{}
		m.question = nil
		return q.next
	case "up":
		q.Choice = max(0, q.Choice-1)
		q.Scroll = 0
	case "down":
		q.Choice = min(custom, q.Choice+1)
		q.Scroll = 0
	case "pgup":
		q.Scroll -= max(1, m.height-5)
	case "pgdown":
		q.Scroll += max(1, m.height-5)
	case "ctrl+v", "f6":
		if q.reason == "" && !q.pasting {
			q.Choice = custom
			q.pasting = true
			lang := m.Lang
			// Tag the clipboard result with the question that requested it.
			return func() tea.Msg { a, e := clipboardImage(lang); return questionPaste{q, pasteResult{a, e}} }
		}
	case "ctrl+u":
		if len(q.Images) > 0 {
			q.Images = q.Images[:len(q.Images)-1]
		}
	case "enter":
		if q.pasting {
			return nil
		}
		r := tools.Result{}
		if q.Choice < custom {
			r.Text = q.Options[q.Choice]
		} else {
			r.Text = string(q.Text)
			for _, a := range q.Images {
				r.Images = append(r.Images, tools.Image{Path: a.Info.Name, MIME: a.Info.MIME, Data: a.Data})
			}
		}
		if q.reason != "" {
			m.question = nil
			return m.resolveProgress(q.reason, r.Text)
		}
		q.reply <- r
		m.question = nil
		return q.next
	case "left":
		q.Pos = max(0, q.Pos-1)
	case "right":
		q.Pos = min(len(q.Text), q.Pos+1)
	case "home", "ctrl+a":
		q.Pos = 0
	case "end", "ctrl+e":
		q.Pos = len(q.Text)
	case "backspace":
		if q.Choice == custom && q.Pos > 0 {
			q.Text = append(q.Text[:q.Pos-1], q.Text[q.Pos:]...)
			q.Pos--
		}
	case "delete":
		// Only the custom field is editable, and forward delete keeps its position.
		if q.Choice == custom && q.Pos < len(q.Text) {
			q.Text = append(q.Text[:q.Pos], q.Text[q.Pos+1:]...)
		}
	default:
		if key.Type == tea.KeyRunes || key.Type == tea.KeySpace {
			q.Choice = custom
			x := []rune(tui.Clean(string(key.Runes)))
			q.Text = append(q.Text[:q.Pos], append(x, q.Text[q.Pos:]...)...)
			q.Pos += len(x)
			q.Scroll = 0
		}
	}
	return nil
}
