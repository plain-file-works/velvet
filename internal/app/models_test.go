package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// TestSettingsTextEntryCursor replaces digits inside a prefilled setting
// and verifies that the cursor follows the edit before confirmation.
func TestSettingsTextEntryCursor(t *testing.T) {
	p := &textEntry{value: []rune("128000"), width: 40, height: 8}
	p.Init()
	if p.pos != len(p.value) {
		t.Fatal("the cursor should start at the end of the prefilled value")
	}
	for _, key := range []tea.KeyMsg{
		{Type: tea.KeyHome}, {Type: tea.KeyDelete}, {Type: tea.KeyRunes, Runes: []rune("2")},
		{Type: tea.KeyRight}, {Type: tea.KeyBackspace}, {Type: tea.KeyRunes, Runes: []rune("4")},
	} {
		p.Update(key)
	}
	if string(p.value) != "248000" || p.pos != 2 || !strings.Contains(p.View(), "24\x1b[7m8\x1b[27m000") {
		t.Fatalf("wrong edit or cursor: %q at %d", p.value, p.pos)
	}
	p.Update(tea.KeyMsg{Type: tea.KeyEnd})
	p.Update(tea.KeyMsg{Type: tea.KeyLeft})
	p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !p.ok || p.pos != len(p.value)-1 {
		t.Fatal("cursor movement or confirmation failed")
	}
}

// Both picker entry points use the provider's catalog and the active credential.
func TestModelCatalog(t *testing.T) {
	for _, tc := range []struct{ mode, body, want string }{
		{"compatible", `{"data":[{"id":"local-a"},{"id":"local-b"}]}`, "local-a,local-b"},
		{"demo", `{"models":[{"slug":"hidden"},{"slug":"visible","visibility":"list"}]}`, "visible"},
		{"oauth", `{"models":[{"slug":"hidden"},{"slug":"visible","visibility":"list"}]}`, "visible"},
	} {
		version := ""
		if tc.mode == "demo" {
			version = "0.174.0"
		}
		// Check the catalog URL and authorization and return the selected provider's fixture.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("client_version") != version || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer test" {
				t.Error("incorrect catalog request")
			}
			w.Write([]byte(tc.body))
		}))
		ids, err := listModels(context.Background(), connection{endpoint: srv.URL + "/v1", key: "test"}, tc.mode, version)
		srv.Close()
		if err != nil || strings.Join(ids, ",") != tc.want {
			t.Fatal(ids, err)
		}
	}
}

// A delayed catalog keeps the loading view interactive, then opens the preselected row.
func TestCatalogScreen(t *testing.T) {
	p := &catalogScreen{current: "b"}
	p.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if !strings.Contains(p.View(), "Loading models") {
		t.Fatal("missing loading state")
	}
	if _, cmd := p.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("confirmed before loading")
	}
	if _, cmd := p.Update(tea.KeyMsg{Type: tea.KeyEsc}); cmd == nil {
		t.Fatal("cannot cancel loading")
	}
	model, _ := p.Update(catalogResult{ids: []string{"a", "b"}})
	list := model.(*tui.Picker)
	if list.Index != 1 || list.Height != 15 {
		t.Fatal("lost selection or dimensions")
	}
}

// TestModelInputLimitPrecedence checks the effective budget against both catalog
// shapes and confirms that explicit configuration skips the provider lookup.
func TestModelInputLimitPrecedence(t *testing.T) {
	for _, scenario := range []struct {
		name, catalog  string
		override, want int
	}{
		{name: "configured override", override: 5000, want: 5000},
		{name: "split input limit", catalog: `{"data":[{"id":"test","max_input_tokens":16000,"context_window":32000}]}`, want: 16000},
		{name: "context caps conflicting input limit", catalog: `{"data":[{"id":"test","max_input_tokens":48000,"context_window":32000}]}`, want: 32000},
		{name: "equal limits", catalog: `{"data":[{"id":"test","max_input_tokens":32000,"context_window":32000}]}`, want: 32000},
		{name: "input limit alone", catalog: `{"data":[{"id":"test","max_input_tokens":16000}]}`, want: 16000},
		{name: "subscription model and context reserve", catalog: `{"models":[{"slug":"test","context_window":32000,"max_tokens":8192}]}`, want: 28800},
		{name: "compatible context length", catalog: `{"data":[{"id":"test","context_length":8000}]}`, want: 7200},
		{name: "missing model falls back", catalog: `{"data":[{"id":"other","context_window":32000}]}`, want: 128000},
	} {
		// Run the real catalog resolver against the provider shape for this case.
		t.Run(scenario.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if scenario.override > 0 || r.URL.Path != "/models" {
					t.Error("unexpected model catalog request")
				}
				w.Write([]byte(scenario.catalog))
			}))
			defer server.Close()
			conn := connection{endpoint: server.URL, model: "test"}
			config := connectionConfig{MaxInputTokens: map[string]int{"test": scenario.override}}
			if got := modelInputLimit(context.Background(), conn, config); got != scenario.want {
				t.Fatalf("input limit = %d, want %d", got, scenario.want)
			}
		})
	}
}
