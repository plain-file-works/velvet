package app

import (
	"slices"

	"velvet/internal/acf"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// historyLoaded carries the archived journal and its display lines or a
// read error. Archived messages are never added to the model context.
type historyLoaded struct {
	journal acf.ArchivedHistory
	lines   []tui.Line
	err     error
}

// historyLoad keeps a result available while the settings screen temporarily
// stops the chat program. Closing done publishes the worker's result.
type historyLoad struct {
	done   chan struct{}
	result historyLoaded
}

// loadHistory starts one worker for the existing archive and returns a command
// that can wait again if the chat screen is recreated during loading.
func (m *ui) loadHistory() tea.Cmd {
	if !m.s.file.HistoryPending() {
		return nil
	}
	if m.historyLoad == nil {
		load := &historyLoad{done: make(chan struct{})}
		m.historyLoad = load
		read, err := m.s.file.SnapshotHistory()
		if err != nil {
			load.result.err = err
			close(load.done)
		} else {
			// Build display lines off the UI loop using only worker-owned state.
			go func() {
				defer close(load.done)
				view := session{resources: make(map[string]acf.Resource)}
				load.result.journal, load.result.err = read(view.visit)
				load.result.lines = view.lines
			}()
		}
	}
	load := m.historyLoad
	// wait can deliver a completed result to a new chat program after settings.
	wait := func() tea.Msg {
		<-load.done
		return load.result
	}
	return wait
}

// applyHistory prepends archived lines and shifts both reading positions by
// the same number of entries. A newer compaction wins over a stale snapshot.
func (m *ui) applyHistory(result historyLoaded) {
	m.historyLoad = nil
	if result.err != nil {
		if m.s.file.HistoryPending() {
			m.status = m.Lang.T("read_error", tui.Clean(result.err.Error()))
		}
		return
	}
	if m.s.file.AdoptHistory(result.journal) {
		m.s.lines = slices.Concat(result.lines, m.s.lines)
		m.scroll.Prepend(len(result.lines))
		m.otherScroll.Prepend(len(result.lines))
		m.resetHistoryView()
	}
}

// resetHistoryView invalidates both layout caches when display indices change.
func (m *ui) resetHistoryView() {
	m.history, m.transcriptHistory = tui.HistoryCache{}, tui.HistoryCache{}
	clear(m.summaryRows)
}
