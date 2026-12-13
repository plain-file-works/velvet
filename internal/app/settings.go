package app

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"velvet/internal/tui/i18n"

	"velvet/internal/tui"

	"github.com/pelletier/go-toml/v2"
)

var languageCodes = []i18n.Language{"en", "ru", "th"}
var languageNames = []string{"English", "Русский", "ไทย"}

// languageIndex maps a stored language code to its picker index, defaulting to English.
func languageIndex(lang i18n.Language) int { return max(0, slices.Index(languageCodes, lang)) }

// Connections appear in file order. Active references a unique connection name.
type config struct {
	Language    i18n.Language      `toml:"language,omitempty"`
	AutoApprove *[]string          `toml:"auto_approve,omitempty"`
	Approvals   approvalMode       `toml:"approvals,omitempty"`
	Active      string             `toml:"active"`
	Connections []connectionConfig `toml:"connections"`
}

// connectionConfig describes a provider, its credentials, and settings keyed by model ID.
type connectionConfig struct {
	MaxInputTokens       map[string]int    `toml:"max_input_tokens,omitempty"`
	ReasoningEffort      map[string]string `toml:"reasoning_effort,omitempty"`
	Name                 string            `toml:"name"`
	Type                 string            `toml:"type"`
	BaseURL              string            `toml:"base_url,omitempty"`
	Model                string            `toml:"model,omitempty"`
	APIKey               string            `toml:"api_key,omitempty"`
	KeyEnv               string            `toml:"key_env,omitempty"`
	KeyFile              string            `toml:"key_file,omitempty"`
	CatalogClientVersion string            `toml:"catalog_client_version,omitempty"`
}

// readConfig loads the shared settings or supplies the first-run connections.
func readConfig(path string) (config, error) {
	var cfg config
	b, err := readLocalFile(path)
	switch {
	case err == nil:
		if err := toml.Unmarshal(b, &cfg); err != nil {
			return cfg, err
		}
	case errors.Is(err, os.ErrNotExist):
		cfg.Connections = []connectionConfig{
			{Name: "ChatGPT", Type: "chatgpt"},
			{Name: "OpenAI API", Type: "responses", BaseURL: resource, Model: "gpt-4.1-mini", KeyEnv: "OPENAI_API_KEY"},
		}
	default:
		return cfg, err
	}
	return cfg, cfg.validate()
}

// reloadSettings refreshes preferences before opening F2 and keeps the chat's active connection and model.
func (m *ui) reloadSettings(path string) (config, error) {
	cfg, err := readConfig(path)
	if err != nil {
		return cfg, err
	}
	m.Lang, m.approvals, m.autoApprove = cfg.Language, cfg.Approvals, cfg.AutoApprove
	// The picker should mark the current chat's connection even if another window selected a different default.
	cfg.Active = m.mode
	if i := cfg.index(m.mode); i >= 0 {
		m.applyModelPreferences(cfg.Connections[i])
	}
	return cfg, nil
}

// applyModelPreferences updates the live request options and invalidates estimates affected by their changes.
func (m *ui) applyModelPreferences(profile connectionConfig) {
	oldLimit, oldEffort := m.profile.MaxInputTokens[m.model], m.profile.ReasoningEffort[m.model]
	m.profile.MaxInputTokens, m.profile.ReasoningEffort = profile.MaxInputTokens, profile.ReasoningEffort
	m.contextState.profile = m.profile
	if limit := profile.MaxInputTokens[m.model]; limit != oldLimit {
		m.contextState.limit = limit
		// Removing the manual override restores the last known automatic limit.
		if limit == 0 {
			m.contextState.limit = m.contextState.automaticLimit
		}
		m.estimate.limit = 0
	}
	// Reasoning changes the request estimate when there is no measured usage yet.
	if profile.ReasoningEffort[m.model] != oldEffort && m.contextState.previousUsage == 0 {
		m.estimate = contextEstimate{}
	}
}

// index finds a configured connection by its unique name so callers can update or activate it.
func (c config) index(name string) int {
	// Use connection name equality so order changes preserve references to the same provider.
	return slices.IndexFunc(c.Connections, func(v connectionConfig) bool { return v.Name == name })
}

// Validate references before opening the picker or resolving any credentials.
func (c config) validate() error {
	if c.Approvals != "" && c.Approvals != approveByPolicy && c.Approvals != approveAll {
		return fmt.Errorf("unknown approvals setting %q", c.Approvals)
	}
	if len(c.Connections) == 0 {
		return errors.New("define at least one [[connections]] entry in config.toml")
	}
	var names []string
	for _, v := range c.Connections {
		if strings.TrimSpace(v.Name) == "" || slices.Contains(names, v.Name) {
			return fmt.Errorf("missing or duplicate connection name %q", v.Name)
		}
		if v.Type != "chatgpt" && v.Type != "responses" && v.Type != "chat-completions" {
			return fmt.Errorf("unknown type %q for connection %q", v.Type, v.Name)
		}
		for model, limit := range v.MaxInputTokens {
			if model == "" || limit <= 0 {
				return fmt.Errorf("invalid max_input_tokens for %q on %q", model, v.Name)
			}
		}
		for model, effort := range v.ReasoningEffort {
			if strings.TrimSpace(model) == "" || effort == "" || !slices.Contains(reasoningEfforts, effort) {
				return fmt.Errorf("invalid reasoning_effort %q for %q on %q", effort, model, v.Name)
			}
		}
		// Allow anonymous endpoints, but never choose between competing credentials.
		sources := 0
		for _, value := range []string{v.APIKey, v.KeyEnv, v.KeyFile} {
			if value != "" {
				sources++
			}
		}
		if sources > 1 {
			return fmt.Errorf("choose at most one of api_key, key_env or key_file for %q", v.Name)
		}
		names = append(names, v.Name)
	}
	if c.Active != "" && !slices.Contains(names, c.Active) {
		return fmt.Errorf("active connection %q was not found. Available: %s", c.Active, strings.Join(names, ", "))
	}
	return nil
}

// connection validates the endpoint and resolves its credential. A relative key file is
// interpreted beside the configuration file.
func (c connectionConfig) connection(dir string) (endpoint, key string, err error) {
	endpoint = strings.TrimRight(c.BaseURL, "/")
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || c.Model == "" {
		return "", "", fmt.Errorf("configure base_url and model for %q", c.Name)
	}
	if c.APIKey != "" {
		key = c.APIKey
	} else if c.KeyEnv != "" {
		key = os.Getenv(c.KeyEnv)
		if key == "" {
			return "", "", fmt.Errorf("set %s for the compatible endpoint", c.KeyEnv)
		}
	} else if c.KeyFile != "" {
		p := c.KeyFile
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return "", "", e
		}
		key = strings.TrimSpace(string(b))
		if key == "" {
			return "", "", errors.New("empty compatible key file")
		}
	}
	return endpoint, key, nil
}

var errSelectionCancelled = errors.New("selection cancelled")

// choose opens a list with the current value highlighted.
func choose(p *tui.Picker) (int, error) {
	_, e := runScreen(p)
	if e == nil && !p.Confirmed {
		e = errSelectionCancelled
	}
	return p.Index, e
}

// connection connection holds the resolved endpoint, credential and model for one active provider.
type connection struct{ endpoint, key, model string }

// connect resolves settings for the selected provider into request parameters, performing OAuth
// setup when needed.
func connect(profile connectionConfig, dir string, force bool, lang i18n.Language) (connection, error) {
	if profile.Type == "chatgpt" {
		key, model, err := oauthAccount(dir, force, true, false, lang)
		return connection{resource, key, model}, err
	}
	endpoint, key, err := profile.connection(dir)
	return connection{endpoint, key, profile.Model}, err
}

// selectConnection displays each configured name exactly once, in its declared order.
func selectConnection(cfg config) (string, error) {
	var labels []string
	for _, v := range cfg.Connections {
		label := v.Name
		if v.Name == cfg.Active {
			label += "  [" + cfg.Language.T("current") + "]"
		}
		labels = append(labels, label)
	}
	i, err := choose(&tui.Picker{Lang: cfg.Language, Title: cfg.Language.T("settings") + " / " + cfg.Language.T("connection"), Choices: labels, Index: max(0, cfg.index(cfg.Active))})
	if errors.Is(err, errSelectionCancelled) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return cfg.Connections[i].Name, nil
}

// contextLimitLabel shows whether the active model's limit comes from a manual override.
func (m *ui) contextLimitLabel() (value, detail string) {
	if limit := m.profile.MaxInputTokens[m.model]; limit > 0 {
		return tui.CompactTokenCount(limit), m.Lang.T("context_limit_manual")
	}
	value = m.Lang.T("context_limit_auto")
	if m.contextState.limit > 0 && m.contextState.identity == m.contextIdentity() {
		detail = tui.CompactTokenCount(m.contextState.limit)
	}
	return value, detail
}

// changeContextLimit edits the selected model's override or switches it back to automatic.
func (m *ui) changeContextLimit(path string) error {
	manual := m.profile.MaxInputTokens[m.model]
	title := m.Lang.T("settings") + " / " + m.Lang.T("context_limit")
	index := 0
	if manual > 0 {
		index = 1
	}
	option, err := choose(&tui.Picker{
		Lang: m.Lang, Title: title, Index: index,
		Choices: []string{m.Lang.T("context_limit_auto"), m.Lang.T("context_limit_manual")},
	})
	if err != nil {
		return err
	}
	if option == 0 {
		return m.saveContextLimit(path, 0)
	}

	entry := &textEntry{Lang: m.Lang, prompt: m.Lang.T("context_limit_tokens")}
	current := manual
	if current == 0 {
		current = m.contextState.limit
	}
	if current > 0 {
		entry.value = []rune(strconv.Itoa(current))
	}
	var limit int
	// Keep the input open with a localized validation error until it contains a positive integer.
	entry.validate = func(value string) string {
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return m.Lang.T("context_limit_invalid")
		}
		limit = n
		return ""
	}
	if _, err := runScreen(entry); err != nil || !entry.ok {
		return err
	}
	return m.saveContextLimit(path, limit)
}

// saveContextLimit publishes the override before updating the header and request budget.
func (m *ui) saveContextLimit(path string, limit int) error {
	// Update only this model's override in the current connection.
	profile, err := updateConnection(path, m.mode, func(c *connectionConfig) {
		c.MaxInputTokens = setModelOverride(c.MaxInputTokens, m.model, limit)
	})
	if err != nil {
		return err
	}
	m.applyModelPreferences(profile)
	m.status = ""
	return nil
}

// setModelOverride updates one model in a decoded config. The zero value restores the provider default.
func setModelOverride[V comparable](overrides map[string]V, model string, value V) map[string]V {
	var automatic V
	if value == automatic {
		delete(overrides, model)
	} else {
		if overrides == nil {
			overrides = make(map[string]V)
		}
		overrides[model] = value
	}
	return overrides
}

// saveActiveConnection changes the default connection after successful setup.
func saveActiveConnection(path, name string) error {
	// Validation below checks that the selected connection still exists.
	return updateConfig(path, func(cfg *config) error {
		cfg.Active = name
		return nil
	})
}

// updateConnection applies a change to the named connection in the latest config and returns that connection.
func updateConnection(path, name string, edit func(*connectionConfig)) (connectionConfig, error) {
	var profile connectionConfig
	// A connection removed while the picker was open cannot receive the edit.
	err := updateConfig(path, func(cfg *config) error {
		i := cfg.index(name)
		if i < 0 {
			return fmt.Errorf("connection %q was not found in config.toml", name)
		}
		edit(&cfg.Connections[i])
		profile = cfg.Connections[i]
		return nil
	})
	return profile, err
}

// updateConfig serializes settings edits and publishes each change against the latest saved config.
func updateConfig(path string, edit func(*config) error) error {
	// Atomic replacement changes the config inode. A separate lock remains shared by all writers.
	lock, err := openLocalLock(filepath.Join(filepath.Dir(path), "config.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, err := readConfig(path)
	if err != nil {
		return err
	}
	if err := edit(&cfg); err != nil {
		return err
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	b, err := toml.Marshal(cfg)
	if err != nil {
		return err
	}
	return atomicSave(path, b)
}
