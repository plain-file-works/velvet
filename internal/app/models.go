package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"velvet/internal/api"
	"velvet/internal/tui/i18n"

	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// contextIdentity scopes the in-memory compaction window to the active connection and model.
func (m *ui) contextIdentity() string { return m.mode + "@" + m.endpoint + "#" + m.model }

// listModels reads either an OpenAI-compatible catalog or the subscription's visible slugs.
func listModels(ctx context.Context, conn connection, mode, catalogVersion string) ([]string, error) {
	catalog, err := fetchCatalog(ctx, conn, catalogVersion)
	if err != nil {
		return nil, err
	}
	var ids []string
	if catalog.Models != nil && (mode == "chatgpt" || catalog.Data == nil) {
		for _, m := range catalog.Models {
			if m.Visibility == "list" && m.Slug != "" {
				ids = append(ids, m.Slug)
			}
		}
	} else {
		for _, m := range catalog.Data {
			if m.ID != "" {
				ids = append(ids, m.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("no models listed")
	}
	return ids, nil
}

// catalogScreen keeps the alternate screen active while the provider handles GET /models.
type catalogScreen struct {
	Lang          i18n.Language
	load          tea.Cmd
	current       string
	manual        bool
	width, height int
	err           error
}

// catalogResult returns the provider's model IDs or lookup error to the picker.
type catalogResult struct {
	ids []string
	err error
}

// Init starts the catalog request after Bubble Tea mounts the loading screen.
func (p *catalogScreen) Init() tea.Cmd { return p.load }

// View renders the loading state using the latest terminal dimensions and exposes cancellation.
func (p *catalogScreen) View() string {
	w := max(1, p.width)
	return strings.Repeat("\n", max(0, p.height-3)) + tui.ComposerRow(tui.ControlRow("  "+p.Lang.T("settings")+" / "+p.Lang.T("model"), w), w) + "\n" + tui.ComposerRow(tui.ControlRow("  "+p.Lang.T("loading"), w), w) + "\n" + tui.ControlRow("  "+tui.Hint("Esc", p.Lang.T("cancel")), w)
}

// Switch views within the running program, retaining its latest terminal dimensions.
func (p *catalogScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = v.Width, v.Height
	case tea.KeyMsg:
		if v.Type == tea.KeyEsc || v.Type == tea.KeyCtrlC {
			return p, tea.Quit
		}
	case catalogResult:
		if v.err != nil {
			if p.manual {
				return &textEntry{Lang: p.Lang, width: p.width, height: p.height}, nil
			}
			p.err = v.err
			return p, tea.Quit
		}
		return &tui.Picker{Lang: p.Lang, Width: p.width, Height: p.height, Title: p.Lang.T("settings") + " / " + p.Lang.T("model"), Choices: v.ids, Index: max(0, slices.Index(v.ids, p.current))}, nil
	}
	return p, nil
}

// pickModel starts the request from Init so the loading panel is already mounted.
// Leaving the panel also cancels a pending request.
func pickModel(ctx context.Context, conn connection, mode, catalogVersion string, lang i18n.Language) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Deliver model metadata to the loading view after the provider responds.
	screen := &catalogScreen{Lang: lang, current: conn.model, manual: mode == "responses", load: func() tea.Msg {
		ids, err := listModels(ctx, conn, mode, catalogVersion)
		return catalogResult{ids, err}
	}}
	final, err := runScreen(screen)
	if err != nil {
		return "", err
	}
	switch p := final.(type) {
	case *tui.Picker:
		if p.Confirmed {
			return p.Choices[p.Index], nil
		}
	case *textEntry:
		if p.ok {
			return strings.TrimSpace(string(p.value)), nil
		}
	case *catalogScreen:
		if p.err != nil {
			return "", p.err
		}
	}
	return "", errSelectionCancelled
}

// changeModel publishes the new default before applying it to the open chat.
func (m *ui) changeModel(path string) error {
	if m.connectionType == "chatgpt" {
		key, model, err := oauthAccount(m.configDir, false, false, true, m.Lang)
		if err != nil {
			return err
		}
		m.key, m.model = key, model
	} else {
		model, err := pickModel(context.Background(), connection{m.endpoint, m.key, m.model}, m.connectionType, m.profile.CatalogClientVersion, m.Lang)
		if err != nil {
			return err
		}
		// The selected model belongs to this chat's connection, even if the global default changed.
		_, err = updateConnection(path, m.mode, func(c *connectionConfig) {
			c.Model = model
		})
		if err != nil {
			return err
		}
		m.profile.Model, m.model = model, model
	}
	m.status = m.Lang.T("model_selected")
	return nil
}

// textEntry collects a settings value and can validate it before closing.
type textEntry struct {
	Lang            i18n.Language
	prompt          string
	allowSpaces     bool
	detail          string
	validate        func(string) string
	validationError string
	value           []rune
	pos             int
	ok              bool
	width, height   int
}

// Init starts the cursor at the end of a prefilled value. A picker fallback
// starts with an empty value, for which the zero cursor position is valid.
func (p *textEntry) Init() tea.Cmd {
	p.pos = len(p.value)
	return nil
}

// Update keeps edits local until confirmation and keeps a validation error in the entry view for correction.
func (p *textEntry) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch k := msg.(type) {
	case tea.WindowSizeMsg:
		p.width, p.height = k.Width, k.Height
	case tea.KeyMsg:
		p.validationError = ""
		switch k.Type {
		case tea.KeyEsc, tea.KeyCtrlC:
			return p, tea.Quit
		case tea.KeyEnter:
			value := strings.TrimSpace(string(p.value))
			if p.validate != nil {
				p.validationError = p.validate(value)
				if p.validationError != "" {
					return p, nil
				}
			}
			if value != "" {
				p.ok = true
				return p, tea.Quit
			}
		case tea.KeyCtrlU:
			if p.validate != nil {
				p.value = nil
				p.pos = 0
			}
		case tea.KeyLeft:
			p.pos = max(0, p.pos-1)
		case tea.KeyRight:
			p.pos = min(len(p.value), p.pos+1)
		case tea.KeyHome, tea.KeyCtrlA:
			p.pos = 0
		case tea.KeyEnd, tea.KeyCtrlE:
			p.pos = len(p.value)
		case tea.KeyBackspace:
			if p.pos > 0 {
				p.value = slices.Delete(p.value, p.pos-1, p.pos)
				p.pos--
			}
		case tea.KeyDelete:
			if p.pos < len(p.value) {
				p.value = slices.Delete(p.value, p.pos, p.pos+1)
			}
		case tea.KeySpace:
			if p.allowSpaces {
				p.value = slices.Insert(p.value, p.pos, ' ')
				p.pos++
			}
		case tea.KeyRunes:
			text := tui.Clean(string(k.Runes))
			if !p.allowSpaces {
				text = strings.Join(strings.Fields(text), "")
			}
			inserted := []rune(strings.ReplaceAll(text, "\n", ""))
			p.value = slices.Insert(p.value, p.pos, inserted...)
			p.pos += len(inserted)
		}
	}
	return p, nil
}

// View places the field and its controls at the bottom of the terminal like the other settings panels.
func (p *textEntry) View() string {
	w := max(1, p.width)
	label := p.prompt
	if label == "" {
		label = p.Lang.T("enter_model")
	}
	detail := p.detail
	if p.validationError != "" {
		detail = p.validationError
	}
	footer := "  " + tui.Hint("Enter", p.Lang.T("confirm")) + "   " + tui.Hint("Esc", p.Lang.T("cancel"))
	if p.validate != nil {
		footer += "   " + tui.Hint("Ctrl+U", p.Lang.T("clear"))
	}
	// The settings panel stays one line high. Show the part being edited
	// when a value does not fit beside the prompt marker.
	rows, cursorRow := tui.InputRows("", p.value, p.pos, "", max(1, w-2))
	field := tui.ControlRow("› "+rows[cursorRow], w)
	return strings.Repeat("\n", max(0, p.height-3)) + tui.ComposerRow(tui.ControlRow("  "+tui.WithDetail(label, detail), w), w) + "\n" + tui.ComposerRow(field, w) + "\n" + tui.ControlRow(footer, w)
}

// modelCatalog accepts both the Responses-compatible and subscription catalog shapes.
type catalogModel struct {
	ID, Slug, Visibility string
	MaxInputTokens       int `json:"max_input_tokens"`
	ContextWindow        int `json:"context_window"`
	ContextLength        int `json:"context_length"`
}

// modelCatalog decodes the two response containers used by compatible and subscription model catalogs.
type modelCatalog struct{ Data, Models []catalogModel }

// fetchCatalog retrieves model metadata from the active endpoint under a short deadline so the picker can recover from slow servers.
func fetchCatalog(ctx context.Context, conn connection, catalogVersion string) (modelCatalog, error) {
	var catalog modelCatalog
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	endpoint := conn.endpoint + "/models"
	if catalogVersion != "" {
		endpoint += "?client_version=" + url.QueryEscape(catalogVersion)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return modelCatalog{}, err
	}
	if conn.key != "" {
		req.Header.Set("Authorization", "Bearer "+conn.key)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return modelCatalog{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return modelCatalog{}, api.HTTPError(resp)
	}
	if err = json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		return modelCatalog{}, err
	}
	return catalog, nil
}
