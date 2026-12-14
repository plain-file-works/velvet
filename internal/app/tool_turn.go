package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/gif"
	"path/filepath"

	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/tools"

	tea "github.com/charmbracelet/bubbletea"
)

// callsFrom extracts completed function calls and repairs their arguments before
// review. It rejects missing identity, duplicate IDs and oversized batches.
func callsFrom(output []api.ToolCall) ([]acf.ToolCall, error) {
	var calls []acf.ToolCall
	seen := map[string]bool{}
	for _, v := range output {
		if v.ID == "" || v.Name == "" || seen[v.ID] || len(calls) >= 16 {
			return nil, errors.New("invalid or excessive function calls")
		}
		seen[v.ID] = true
		args := tools.RepairArguments(v.Name, v.Arguments)
		calls = append(calls, acf.ToolCall{ID: v.ID, Function: acf.Function{Name: v.Name, Arguments: args}})
	}
	return calls, nil
}

// toolBatch keeps the assistant response and its calls together while the user reviews or the
// tools execute.
type toolBatch struct {
	answer api.Reply
	calls  []acf.ToolCall
}

// completedTools returns one result per call to the UI for recording, including a declined batch.
type completedTools struct {
	batch   *toolBatch
	results []tools.Result
	denied  bool
}

// deniedTools builds a result for each declined call so the journal retains the request and its
// disposition.
func deniedTools(batch *toolBatch) completedTools {
	results := make([]tools.Result, len(batch.calls))
	for i := range results {
		results[i].Text = "Tool batch declined by user."
	}
	return completedTools{batch, results, true}
}

// runTools dispatches calls in response order from the effective project
// directory. It returns a result for each skipped call if the batch is cancelled.
func runTools(ctx context.Context, dir string, calls []acf.ToolCall) []tools.Result {
	results := make([]tools.Result, len(calls))
	for i, call := range calls {
		if err := ctx.Err(); err != nil {
			results[i].Text = "Error: " + err.Error()
			continue
		}
		results[i] = tools.Execute(ctx, dir, call.Function.Name, call.Function.Arguments)
	}
	return results
}

// startTools starts cancellable work and returns its results to the UI loop through a Bubble Tea
// command.
func (m *ui) startTools(batch *toolBatch) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.busy = true
	m.status = m.Lang.T("running_tools")
	path := m.s.workingDir()
	for _, call := range batch.calls {
		if call.Function.Name == "ask_question" {
			return interactiveBatch(ctx, path, batch)
		}
	}
	// Run a batch without questions in the background and send its ordered results to the UI.
	return func() tea.Msg { return completedTools{batch, runTools(ctx, path, batch.calls), false} }
}

// saveToolRound commits the assistant calls, tool results and image resources together, preserving
// each provider call ID.
func (s *session) saveToolRound(a api.Reply, calls []acf.ToolCall, results []tools.Result, notices ...string) error {
	assistant := acf.NewRecord(assistantRecord(a, calls), a.Model)
	reply := acf.Message{Role: "user"}
	var additions []acf.Attachment
	// Keep one result block per call so a batch stays paired during replay.
	for i, call := range calls {
		result := results[i]
		block := acf.ToolResult{CallID: call.ID, Name: call.Function.Name, Content: result.Text}
		for _, img := range result.Images {
			r := acf.NewImage(img.MIME, len(img.Data))
			r.Name = filepath.Base(img.Path)
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err == nil {
				r.Meta.Width = cfg.Width
				r.Meta.Height = cfg.Height
			}
			additions = append(additions, acf.Attachment{Info: r, Data: img.Data})
			block.Images = append(block.Images, r.ID)
		}
		reply.Results = append(reply.Results, block)
	}
	records := []acf.Record{assistant, acf.NewRecord(reply, "")}
	// Keep the assistant call and its results adjacent and publish any loop
	// warnings in the same archive replacement before the next model request.
	for _, notice := range notices {
		records = append(records, acf.NewRecord(acf.Message{Role: "user", Content: notice}, ""))
	}
	return s.commitMessages(records, additions)
}
