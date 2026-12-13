// Package app coordinates Velvet's commands, terminal interface and conversation lifecycle.
package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"velvet/internal/acf"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// A chat and its modal pickers share the terminal's alternate screen until the chat closes.
var chatScreen bool

const cliSynopsis = "velvet [chat FILE | login | context FILE | --version]"
const cliUsage = "Usage: " + cliSynopsis + "\n\n" +
	"  context FILE  Write the active connection's request body for a saved chat (offline).\n" +
	"  --version     Print the application build version.\n"

// runScreen starts a Bubble Tea view and reuses the chat's alternate screen across settings and dialogs.
func runScreen(model tea.Model, options ...tea.ProgramOption) (tea.Model, error) {
	if chatScreen {
		fmt.Print(ansi.CursorHomePosition)
	} else {
		options = append(options, tea.WithAltScreen())
	}
	return tea.NewProgram(model, options...).Run()
}

// configDir selects one directory for settings, relative key files and OAuth state.
// Resolve launcher symlinks so every shortcut uses the same portable configuration.
func configDir(executable string) (string, error) {
	realPath, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", err
	}
	// Only an absent config permits falling back to the user's settings.
	dir := filepath.Dir(realPath)
	if _, err := os.Lstat(filepath.Join(dir, "config.toml")); !errors.Is(err, os.ErrNotExist) {
		return dir, err
	}
	if base := os.Getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "velvet"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "velvet"), nil
}

// Run handles the offline command or opens the interactive session and keeps
// its draft alive across provider changes.
func Run() error {
	args := os.Args[1:]
	// Informational flags work without initializing configuration or opening a chat.
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h":
			_, err := fmt.Fprint(os.Stdout, cliUsage)
			return err
		case "--version":
			version := "(devel)"
			// Builds without module version metadata still have a printable version.
			if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
				version = info.Main.Version
			}
			_, err := fmt.Fprintln(os.Stdout, "velvet", version)
			return err
		}
	}
	var contextPath string
	if len(args) > 0 && args[0] == "context" {
		if len(args) != 2 || args[1] == "" {
			return errors.New("usage: velvet context FILE")
		}
		contextPath, args = args[1], nil
	}
	force := len(args) == 1 && args[0] == "login"
	if len(args) > 0 && args[0] == "chat" {
		args = args[1:]
	}
	if len(args) > 1 {
		return errors.New("usage: " + cliSynopsis)
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	dir, e := configDir(exe)
	if e != nil {
		return e
	}
	// Offline export reads existing settings and never initializes them.
	if contextPath == "" {
		if e := os.MkdirAll(dir, 0700); e != nil {
			return e
		}
	}
	cfgPath := filepath.Join(dir, "config.toml")
	cfg, e := readConfig(cfgPath)
	if e != nil {
		return e
	}
	if contextPath != "" {
		return writeContext(os.Stdout, contextPath, dir, cfg)
	}
	needsSelection := cfg.Active == ""
	if force || needsSelection {
		mode, err := selectConnection(cfg)
		if err != nil || mode == "" {
			return err
		}
		cfg.Active = mode
	}
	profile := cfg.Connections[cfg.index(cfg.Active)]
	conn, e := connect(profile, dir, force, cfg.Language)
	if e != nil {
		return e
	}
	if force || needsSelection {
		if e = saveActiveConnection(cfgPath, cfg.Active); e != nil {
			return e
		}
	}
	if force {
		fmt.Println("Authentication configured.")
		return nil
	}
	path := ""
	if len(args) == 1 {
		path = args[0]
	} else {
		path = "Chat-" + time.Now().Format("20060102-150405") + "-" + acf.NewID()[:4] + ".acf.zip"
	}
	s, e := openSession(path)
	if e != nil {
		return e
	}
	// Release the archive lock regardless of how the chat view exits.
	defer func() { s.file.Close() }()
	fmt.Print(ansi.SetAltScreenSaveCursorMode, ansi.EraseEntireScreen, ansi.CursorHomePosition)
	chatScreen = true
	// Restore the caller's terminal screen when this chat session returns.
	defer func() {
		chatScreen = false
		fmt.Print(ansi.ResetAltScreenSaveCursorMode)
	}()
	// Review only the active context before starting chat or background history loading.
	if missing := acf.UnpairedTools(s.turns); len(missing) > 0 {
		action, err := choose(tui.RepairPicker(cfg.Language, missing))
		if errors.Is(err, errSelectionCancelled) {
			return nil
		}
		if err != nil || action == 0 {
			return err
		}
		if err := s.file.RemoveUnpaired(missing); err != nil {
			return err
		}
		if err := s.refreshHistory(); err != nil {
			return err
		}
	}
	m := &ui{Lang: cfg.Language, profile: profile, approvals: cfg.Approvals, autoApprove: cfg.AutoApprove, s: s, key: conn.key, model: conn.model, mode: cfg.Active, connectionType: profile.Type, endpoint: conn.endpoint, configDir: dir, width: 80, height: 24}
	const (
		settingModel = iota
		settingReasoning
		settingContextLimit
		settingHistory
		settingConnection
		settingApprovals
		settingProject
		settingLanguage
	)
	for {
		m.settings = false
		_, e = runScreen(m, tea.WithMouseCellMotion())
		if e != nil || !m.settings {
			break
		}
		cfg, err := m.reloadSettings(cfgPath)
		if err != nil {
			m.status = err.Error()
			continue
		}
		dirLabel, dirDetail := s.workingDirLabel(m.Lang)
		limitLabel, limitDetail := m.contextLimitLabel()
		historyModes := []string{m.Lang.T("history_prune"), m.Lang.T("history_keep")}
		historyIndex := 0
		if s.file.KeepFullHistory() {
			historyIndex = 1
		}
		action, err := choose(&tui.Picker{
			Lang: m.Lang, Title: m.Lang.T("settings"),
			Choices: []string{m.Lang.T("model"), m.Lang.T("reasoning_effort"), m.Lang.T("context_limit"), m.Lang.T("full_history"), m.Lang.T("connection"), m.Lang.T("approvals"), m.Lang.T("working_dir"), m.Lang.T("language")},
			Values:  []string{m.model, reasoningLabel(m.Lang, m.profile.ReasoningEffort[m.model]), limitLabel, historyModes[historyIndex], m.mode, m.approvals.label(m.Lang), dirLabel, languageNames[languageIndex(m.Lang)]},
			Details: map[int]string{settingContextLimit: limitDetail, settingHistory: m.Lang.T("history_setting_detail"), settingProject: dirDetail},
		})
		if errors.Is(err, errSelectionCancelled) {
			continue
		}
		if err != nil {
			m.status = err.Error()
			continue
		}
		if action == settingLanguage {
			i, err := choose(&tui.Picker{Lang: m.Lang, Title: m.Lang.T("settings") + " / " + m.Lang.T("language"), Choices: languageNames, Index: languageIndex(m.Lang)})
			if err == nil {
				lang := languageCodes[i]
				// The menu changes only the language in the latest saved settings.
				err = updateConfig(cfgPath, func(saved *config) error {
					saved.Language = lang
					return nil
				})
				if err == nil {
					m.Lang = lang
					m.status = ""
				}
			}
			if err != nil && !errors.Is(err, errSelectionCancelled) {
				m.status = err.Error()
			}
			continue
		}
		if action == settingHistory {
			i, err := choose(&tui.Picker{
				Lang: m.Lang, Title: m.Lang.T("settings") + " / " + m.Lang.T("full_history"),
				Choices: historyModes, Index: historyIndex,
			})
			if err == nil {
				err = s.file.SetKeepFullHistory(i == 1)
			}
			if err != nil && !errors.Is(err, errSelectionCancelled) {
				m.status = err.Error()
			}
			continue
		}
		if action == settingProject {
			current := homePath(s.workingDir())
			entry := &textEntry{Lang: m.Lang, value: []rune(current), allowSpaces: true, prompt: m.Lang.T("enter_path"), detail: dirDetail}
			_, err := runScreen(entry)
			if err == nil && entry.ok && string(entry.value) != current {
				err = s.setWorkingDir(string(entry.value))
			}
			if err != nil {
				m.status = err.Error()
			}
			continue
		}
		if action == settingModel {
			err = m.changeModel(cfgPath)
			if err != nil && !errors.Is(err, errSelectionCancelled) {
				m.status = m.Lang.T("model_error", err.Error())
			}
			continue
		}
		if action == settingContextLimit {
			if err := m.changeContextLimit(cfgPath); err != nil && !errors.Is(err, errSelectionCancelled) {
				m.status = err.Error()
			}
			continue
		}
		if action == settingReasoning {
			if err := m.changeReasoning(cfgPath); err != nil && !errors.Is(err, errSelectionCancelled) {
				m.status = err.Error()
			}
			continue
		}
		if action == settingApprovals {
			screen := newApprovalSettings(cfg)
			_, err := runScreen(screen)
			if err == nil && screen.Confirmed {
				// Publish the mode and its checkboxes together.
				err = updateConfig(cfgPath, func(saved *config) error {
					saved.Approvals, saved.AutoApprove = screen.mode, screen.allowed
					return nil
				})
				if err == nil {
					m.approvals, m.autoApprove = screen.mode, screen.allowed
				}
			}
			if err != nil {
				m.status = err.Error()
			}
			continue
		}
		mode, err := selectConnection(cfg)
		if err != nil {
			m.status = err.Error()
			continue
		}
		if mode == "" || mode == cfg.Active {
			continue
		}
		profile := cfg.Connections[cfg.index(mode)]
		// Keep the previous connection usable if setup or saving the new selection fails.
		candidate, err := connect(profile, dir, false, cfg.Language)
		if err == nil {
			err = saveActiveConnection(cfgPath, mode)
		}
		if err != nil {
			m.status = m.Lang.T("connection_error", err.Error())
			continue
		}
		m.profile = profile
		m.key = candidate.key
		m.model = candidate.model
		m.endpoint = candidate.endpoint
		m.mode = mode
		m.connectionType = profile.Type
		m.status = m.Lang.T("connection_switched")
	}

	if m.cancel != nil {
		m.cancel()
	}
	if m.fatal != nil {
		return m.fatal
	}
	return e
}
