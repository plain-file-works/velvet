package app

import (
	"context"
	"errors"
	"image"
	"strings"

	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/compaction"
	"velvet/internal/tools"
	"velvet/internal/tui"
	"velvet/internal/tui/i18n"

	tea "github.com/charmbracelet/bubbletea"
)

// compactionResult hands a summary to the UI loop and waits for the archive commit.
type compactionResult struct {
	checkpoint compaction.Checkpoint
	saved      chan compactionSave
}

// compactionSave reports the archive boundary change and any write error.
type compactionSave struct {
	removed int
	err     error
}

// chunk carries progress or completion from the request worker to the UI loop, which owns the archive and visible history.
type chunk struct {
	compaction   *compactionResult
	contextState requestContext
	estimate     contextEstimate
	text         string
	summary      string
	summaryDone  bool
	done         bool
	a            api.Reply
	err          error
}

// pasteResult delivers the clipboard read outcome without blocking keyboard input.
type pasteResult struct {
	image acf.Attachment
	err   error
}

// modelLimitLoaded identifies the connection and model whose catalog lookup finished.
type modelLimitLoaded struct {
	identity string
	limit    int
}

// ui owns the active chat, draft, viewport and pending request state. Background work returns
// messages to Update for publication.
type ui struct {
	autoApprove                                           *[]string
	Lang                                                  i18n.Language
	profile                                               connectionConfig
	contextState                                          requestContext
	estimate                                              contextEstimate
	approvals                                             approvalMode
	transcript                                            bool
	scroll, otherScroll                                   tui.Scroll
	summaryLive                                           bool
	summaryRows                                           map[int]int
	historyLoad                                           *historyLoad
	history, transcriptHistory                            tui.HistoryCache
	question                                              *questionScreen
	pending                                               *toolBatch
	reviewOffset                                          int
	reviewDecline                                         bool
	progress                                              toolProgress
	stopped                                               bool
	images                                                []acf.Attachment
	pasting                                               bool
	s                                                     *session
	model, key, mode, connectionType, configDir, endpoint string
	draft                                                 []rune
	pos, width, height                                    int
	partial, status                                       string
	busy, settings                                        bool
	cancel, cancelNext                                    context.CancelFunc
	pendingInput                                          []string
	events                                                chan chunk
	fatal                                                 error
}

// Init estimates the active conversation and starts background work for
// archived history and an unresolved model limit.
func (m *ui) Init() tea.Cmd {
	identity := m.contextIdentity()
	if m.contextState.identity != identity {
		m.contextState = requestContext{
			identity: identity, profile: m.profile, strategy: m.contextState.strategy,
			limit: max(0, m.profile.MaxInputTokens[m.model]),
		}
		m.estimate = contextEstimate{}
	}
	// Preserve the last exact count and estimate the archived input only when
	// opening a chat or returning without a measurement for this model.
	if m.contextState.previousUsage == 0 && m.estimate.tokens == 0 {
		if input, err := m.s.inputFor(); err == nil {
			// A rule read error leaves the initial estimate unknown. The send
			// path reports the error and lets the user retry after fixing it.
			if instructions, err := chatInstructions(m.s.workingDir(), m.s.file.SystemPromptOverride(), m.s.file.ConversationRules()); err == nil {
				adapter := modelAdapter(m.connectionType, "", "")
				request := chatRequest(m.model, instructions, m.profile.ReasoningEffort[m.model])
				if overhead, err := requestOverhead(adapter, request); err == nil {
					m.estimate.tokens = overhead + m.s.compactWindow().Estimate(input, adapter.EstimateMessage)
				}
			}
		}
	}
	history := m.loadHistory()
	if m.contextState.limit > 0 || m.model == "" {
		return history
	}
	conn, profile := connection{m.endpoint, m.key, m.model}, m.profile
	// Load metadata off the UI loop so opening the chat stays responsive.
	// loadLimit returns the catalog result to the UI when the provider responds.
	loadLimit := func() tea.Msg {
		return modelLimitLoaded{identity, modelInputLimit(context.Background(), conn, profile)}
	}
	return tea.Batch(history, loadLimit)
}

// wait converts the next stream event into a Bubble Tea command result.
func wait(c chan chunk) tea.Cmd { return func() tea.Msg { return <-c } }

// beginWork gives Esc control of the entire step. Enter cancels only the
// child, so a summary or an already dispatched tool can finish safely.
func (m *ui) beginWork() (ctx, next context.Context) {
	ctx, m.cancel = context.WithCancel(context.Background())
	next, m.cancelNext = context.WithCancel(ctx)
	m.busy = true
	return ctx, next
}

// endWork releases the finished step and hands its ordered input to the
// UI exactly once, before a continuation can start another worker.
func (m *ui) endWork() []string {
	m.cancel()
	m.busy = false
	input := m.pendingInput
	m.pendingInput = nil
	return input
}

// send submits the draft or continues from committed input. While work is in
// flight, only its completion event may start the replacement request.
func (m *ui) send(retry bool) tea.Cmd {
	if !retry {
		v := strings.TrimSpace(string(m.draft))
		// Keep a draft intact while Esc drains the worker. A retry can
		// also leave an image in the editor, which text steering cannot send.
		if (v == "" && len(m.images) == 0) || (m.busy && (m.stopped || len(m.images) > 0)) {
			return nil
		}
		// Only an explicit submission moves the reader to the latest output.
		m.scroll = tui.Scroll{}
		m.progress = toolProgress{}
		// The clipboard is disabled during work. Keep each text submission
		// separate from the draft the user can immediately start editing.
		if m.busy {
			m.pendingInput = append(m.pendingInput, v)
			m.draft, m.pos = nil, 0
			m.cancelNext()
			return nil
		}
		if e := m.s.userMessage(v, m.images); e != nil {
			m.fatal = e
			return tea.Quit
		}
		m.images = nil
		m.draft = nil
		m.pos = 0
	}
	m.stopped = false
	m.partial = ""
	m.estimate = contextEstimate{}
	m.status = m.Lang.T("working")
	input, err := m.s.inputFor()
	if err != nil {
		m.status = m.Lang.T("read_error", err.Error())
		return nil
	}
	ctx, stream := m.beginWork()
	c := make(chan chunk, 16)
	m.events = c
	key, model, workingDir := m.key, m.model, m.s.workingDir()
	mode, endpoint := m.connectionType, m.endpoint
	state := m.contextState
	if state.identity != m.contextIdentity() {
		state = requestContext{identity: m.contextIdentity(), profile: m.profile, strategy: state.strategy}
	}
	// A new user turn takes a fresh snapshot of the instructions.
	if !retry {
		state.instructions = nil
	}
	state.window = m.s.compactWindow()
	state.systemPromptOverride = m.s.file.SystemPromptOverride()
	state.conversationRules = m.s.file.ConversationRules()
	// The worker handles provider I/O, while archive writes remain on the UI loop.
	go func() {
		// Wait for the archive commit before sending the summary to the model.
		state.saveCompaction = func(checkpoint compaction.Checkpoint) (int, error) {
			saved := make(chan compactionSave, 1)
			select {
			case c <- chunk{compaction: &compactionResult{checkpoint, saved}}:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
			select {
			case result := <-saved:
				return result.removed, result.err
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		if mode == "chatgpt" {
			fresh, _, err := oauth(m.configDir, false, false)
			if err != nil {
				c <- chunk{done: true, err: err}
				return
			}
			key = fresh
		}
		// Forward text and reasoning events until cancellation releases the worker.
		a, e := streamTurn(ctx, stream, endpoint, key, model, workingDir, input, func(d streamDelta) {
			select {
			case c <- chunk{estimate: d.estimate, text: d.Text, summary: d.Summary, summaryDone: d.SummaryDone}:
			case <-stream.Done():
			}
		}, &state)
		state.saveCompaction = nil
		c <- chunk{done: true, a: a, err: e, contextState: state}
	}()
	return wait(c)
}

// finishReply dispatches only current calls. Enter may have arrived after
// the worker finished but before this completion reached the UI loop.
func (m *ui) finishReply(v chunk) tea.Cmd {
	input := m.endWork()
	// Keep a marked estimate when a successful response omitted usage.
	if v.err != nil || v.a.InputTokens > 0 {
		m.estimate = contextEstimate{}
	}
	// Skip stale calls even with full access. A malformed batch is treated
	// like a stream error so the user can still read any partial output.
	var calls []acf.ToolCall
	if v.err == nil && !m.stopped && len(input) == 0 {
		calls, v.err = callsFrom(v.a.Calls)
	}
	if len(calls) > 0 {
		batch := &toolBatch{answer: v.a, calls: calls}
		if m.approvals.needsReview(calls, m.autoApprove) {
			m.pending = batch
			m.reviewOffset = 0
			m.reviewDecline = false
			m.status = m.Lang.T("review")
			return nil
		}
		return m.startTools(batch)
	}

	// A completed text reply belongs before the new input. Partial text
	// stays visible as an interruption and never enters the model context.
	var err error
	if v.err != nil || m.stopped || len(v.a.Calls) > 0 {
		err = m.s.interrupt(m.partial)
		if err == nil && len(input) > 0 {
			err = m.s.commitMessages(nil, nil, input...)
		}
	} else {
		err = m.s.assistantMessage(v.a, input...)
	}
	if err != nil {
		m.fatal = err
		return tea.Quit
	}
	m.partial, m.status = "", ""
	// Esc and real failures leave the accepted input on disk for Ctrl+R.
	// Only a successful reply or the steer's own cancellation can continue.
	switch {
	case m.stopped:
		m.status = m.Lang.T("stopped")
	case len(input) > 0 && (v.err == nil || errors.Is(v.err, context.Canceled)):
		return m.send(true)
	case v.err != nil:
		m.status = m.Lang.T("request_error", tui.Clean(v.err.Error()))
	}
	return nil
}

// Update handles keyboard input, stream updates and completed tool batches on the UI loop.
func (m *ui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case historyLoaded:
		m.applyHistory(v)
	case modelLimitLoaded:
		// Ignore a late lookup for another model or a limit resolved by a request.
		if v.identity == m.contextIdentity() && m.contextState.limit == 0 {
			m.contextState.limit = v.limit
			m.contextState.automaticLimit = v.limit
		}
		return m, nil
	case *questionScreen:
		if m.stopped {
			return m, v.next
		}
		// A question can reach the UI just after a steer. Release its
		// worker without presenting a stale prompt or consuming the draft.
		if len(m.pendingInput) > 0 {
			v.reply <- tools.Result{}
			return m, v.next
		}
		v.Lang = m.Lang
		m.question = v
		return m, nil
	case questionPaste:
		if m.question == v.screen {
			v.screen.pasting = false
			if v.err != nil {
				v.screen.Status = v.err.Error()
			} else {
				v.screen.Images = append(v.screen.Images, v.image)
				v.screen.Status = ""
			}
		}
		return m, nil
	case completedTools:
		m.scroll.NewActivity, m.otherScroll.NewActivity = true, true
		// Direct user guidance starts a fresh run. Save it after all results
		// in the same ZIP replacement, without counting skipped calls as failures.
		input := m.endWork()
		var reason string
		if !m.stopped && !v.denied && len(input) == 0 {
			input, reason = m.progress.observe(v)
		}
		if err := m.s.saveToolRound(v.batch.answer, v.batch.calls, v.results, input...); err != nil {
			m.fatal = err
			return m, tea.Quit
		}
		m.partial = ""
		if m.stopped || v.denied {
			m.status = m.Lang.T("tool_stopped")
			return m, nil
		}
		if reason != "" {
			return m, m.reviewProgress(reason)
		}
		return m, m.send(true)
	case pasteResult:
		m.pasting = false
		if v.err != nil {
			m.status = v.err.Error()
		} else {
			m.images = append(m.images, v.image)
			m.status = ""
		}
	case tea.WindowSizeMsg:
		m.width = v.Width
		m.height = v.Height
	case chunk:
		if v.estimate.tokens > 0 {
			m.estimate = v.estimate
			return m, wait(m.events)
		}
		if v.compaction != nil {
			result := compactionSave{err: context.Canceled}
			if !m.stopped {
				result.removed, result.err = m.s.saveCompaction(v.compaction.checkpoint)
				// The archive replay can replace every display entry.
				m.resetHistoryView()
			}
			v.compaction.saved <- result
			return m, wait(m.events)
		}
		// Both layouts can be paused, even when only one is on screen.
		m.scroll.NewActivity, m.otherScroll.NewActivity = true, true
		if v.done && v.contextState.identity != "" {
			m.contextState = v.contextState
		}
		if v.summary != "" {
			if !m.summaryLive {
				m.s.lines = append(m.s.lines, tui.Line{Role: "reasoning", Streaming: true})
				m.summaryLive = true
			}
			m.s.lines[len(m.s.lines)-1].Text += v.summary
			return m, wait(m.events)
		}
		// Close the current reasoning block before assistant text or completion.
		if m.summaryLive && (v.done || v.summaryDone || v.text != "") {
			// The transcript always shows full reasoning. Preserve an expanded
			// block only if the compact reader was looking at it when it ended.
			compact := &m.scroll
			if m.transcript {
				compact = &m.otherScroll
			}
			i := len(m.s.lines) - 1
			m.s.lines[i].Expanded = compact.Reading(i)
			m.s.lines[i].Streaming = false
			m.summaryLive = false
		}
		if v.summaryDone {
			return m, wait(m.events)
		}
		if !v.done {
			// Keep deltas in memory so each reply requires only one ZIP replacement.
			m.partial += v.text
			m.status = m.Lang.T("receiving")
			return m, wait(m.events)
		}
		return m, m.finishReply(v)
	case tea.MouseMsg:
		if v.Action != tea.MouseActionPress {
			return m, nil
		}
		const wheelStep = 3
		var delta int
		switch v.Button {
		case tea.MouseButtonLeft:
			// Dialogs own the mouse until their own interaction finishes.
			if m.pending == nil && m.question == nil && image.Pt(v.X, v.Y).In(m.scroll.Button) {
				m.scroll = tui.Scroll{}
				return m, nil
			}
			// Only the visible chat exposes clickable disclosure rows.
			if m.pending == nil && m.question == nil && !m.transcript {
				if i, ok := m.summaryRows[v.Y]; ok {
					m.s.lines[i].Expanded = !m.s.lines[i].Expanded
					m.history.Invalidate(i)
				}
			}
			return m, nil
		case tea.MouseButtonWheelUp:
			delta = wheelStep
		case tea.MouseButtonWheelDown:
			delta = -wheelStep
		default:
			return m, nil
		}
		if m.question != nil {
			m.question.Scroll -= delta
		} else if m.pending != nil {
			m.reviewOffset = max(0, m.reviewOffset-delta)
		} else {
			m.scroll.Delta += delta
		}
	case tea.KeyMsg:
		if m.question != nil {
			return m, m.questionKey(v)
		}
		if m.pending != nil {
			batch := m.pending
			switch v.String() {
			case "up", "down":
				m.reviewDecline = !m.reviewDecline
			case "enter":
				if m.reviewDecline {
					m.pending = nil
					return m.Update(deniedTools(batch))
				}
				fallthrough
			case "f5":
				m.pending = nil
				return m, m.startTools(batch)
			case "esc", "ctrl+c":
				m.pending = nil
				return m.Update(deniedTools(batch))
			case "pgdown":
				m.reviewOffset += tui.ReviewPageSize(m.height)
			case "pgup":
				m.reviewOffset = max(0, m.reviewOffset-tui.ReviewPageSize(m.height))
			}
			return m, nil
		}
		switch v.String() {
		case "ctrl+c", "esc":
			if m.busy {
				m.cancel()
				m.stopped = true
				m.status = m.Lang.T("stopping")
				return m, nil
			}
			return m, tea.Quit
		case "ctrl+v", "f6":
			if !m.pasting && !m.busy {
				m.pasting = true
				m.status = m.Lang.T("clipboard")
				lang := m.Lang
				// Read the clipboard off the UI loop and deliver the result as a chat event.
				return m, func() tea.Msg { a, e := clipboardImage(lang); return pasteResult{a, e} }
			}
		case "ctrl+u":
			if len(m.images) > 0 {
				m.images = m.images[:len(m.images)-1]
			}
		case "f2":
			if m.pasting {
				return m, nil
			}
			if m.busy {
				m.status = m.Lang.T("busy_settings")
				return m, nil
			}
			m.settings = true
			return m, tea.Quit
		case "pgup":
			m.scroll.Delta += max(1, m.height/2)
		case "pgdown":
			m.scroll.Delta -= max(1, m.height/2)
		case "ctrl+end":
			m.scroll = tui.Scroll{}
		case "ctrl+t":
			m.transcript = !m.transcript
			m.scroll, m.otherScroll = m.otherScroll, m.scroll
		case "ctrl+r":
			// Display-only blocks do not determine whether the last turn can retry.
			i := len(m.s.lines) - 1
			for i >= 0 && (m.s.lines[i].Role == "reasoning" || m.s.lines[i].Role == "compaction") {
				i--
			}
			if !m.busy && i >= 0 && (m.s.lines[i].Role == "user" || m.s.lines[i].Role == "interrupted" || m.s.lines[i].Role == "tool") {
				m.progress = toolProgress{}
				// A manual retry can pick up rules edited after a failure or pause.
				m.contextState.instructions = nil
				return m, m.send(true)
			}
		case "enter":
			if !m.pasting {
				return m, m.send(false)
			}
		case "left":
			m.pos = max(0, m.pos-1)
		case "right":
			m.pos = min(len(m.draft), m.pos+1)
		case "home", "ctrl+a":
			m.pos = 0
		case "end", "ctrl+e":
			m.pos = len(m.draft)
		case "backspace":
			if m.pos > 0 {
				m.draft = append(m.draft[:m.pos-1], m.draft[m.pos:]...)
				m.pos--
			}
		case "delete":
			// Forward delete leaves the insertion point in place.
			if m.pos < len(m.draft) {
				m.draft = append(m.draft[:m.pos], m.draft[m.pos+1:]...)
			}
		default:
			if v.Type == tea.KeyRunes || v.Type == tea.KeySpace {
				x := []rune(tui.Clean(string(v.Runes)))
				m.draft = append(m.draft[:m.pos], append(x, m.draft[m.pos:]...)...)
				m.pos += len(x)
			}
		}
	}
	return m, nil
}

// View preserves separate reading positions for the chat and transcript.
func (m *ui) View() string {
	// Keep a small terminal margin and give the text wrappers a usable width.
	w := max(10, m.width-2)
	cache := &m.history
	if m.transcript {
		cache = &m.transcriptHistory
	}
	history := cache.Frame(m.s.lines, m.partial, m.transcript, w, m.Lang)
	if m.question != nil {
		return m.question.View(w, m.height, history)
	}
	if m.pending != nil {
		return tui.Approval(w, m.height, m.s.workingDir(), m.pending.calls, &m.reviewOffset, m.reviewDecline, history, m.Lang)
	}
	if m.summaryRows == nil {
		m.summaryRows = make(map[int]int)
	}
	chat := tui.Chat{SummaryRows: m.summaryRows, Lang: m.Lang, Draft: m.draft, Pos: m.pos, Height: m.height, Scroll: m.scroll, Images: m.images, Path: m.s.path, WorkingDir: homePath(m.s.workingDir()), Model: m.model, Mode: m.mode, Status: m.status, Transcript: m.transcript}
	chat.Busy = m.busy
	if len(m.pendingInput) > 0 && !m.stopped {
		chat.Status = m.Lang.T("steering", len(m.pendingInput))
	}
	if m.contextState.identity == m.contextIdentity() {
		chat.ContextUsed = m.contextState.previousUsage
		chat.ContextLimit = m.contextState.limit
	}
	if m.estimate.tokens > 0 && (m.busy || m.contextState.identity == m.contextIdentity()) {
		chat.ContextUsed = m.estimate.tokens
		if m.estimate.limit > 0 {
			chat.ContextLimit = m.estimate.limit
		}
		chat.ContextEstimated = true
	}
	view := chat.View(history, w)
	m.scroll = chat.Scroll
	return view
}
