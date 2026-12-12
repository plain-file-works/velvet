package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"velvet/internal/tui/i18n"
)

// projectDir resolves the stored path against the archive, including after a move.
func (s *session) projectDir() string {
	base := filepath.Dir(s.path)
	if s.file == nil {
		return base
	}
	path := s.file.ProjectDir()
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

// projectDirLabel distinguishes an explicit selection from the archive-relative default.
func (s *session) projectDirLabel(lang i18n.Language) (label, detail string) {
	path := homePath(s.projectDir())
	if s.file == nil || s.file.ProjectDir() == "" {
		return lang.T("unset"), lang.T("chat_folder", path)
	}
	return path, ""
}

// homePath abbreviates the home directory only at a path-component boundary.
func homePath(path string) string {
	home, err := os.UserHomeDir()
	if err == nil {
		if path == home {
			return "~"
		}
		if strings.HasPrefix(path, home+"/") {
			return "~" + strings.TrimPrefix(path, home)
		}
	}
	return path
}

// setProjectDir validates a selection and stores it relative to the chat for portability.
func (s *session) setProjectDir(path string) error {
	base := filepath.Dir(s.path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
	}
	// Resolve typed relative paths from the archive so selection and later replay share a base.
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", path)
	}
	stored, err := filepath.Rel(base, path)
	if err != nil {
		return err
	}
	// Selecting the archive's own folder restores the implicit default and removes its metadata entry.
	if stored == "." {
		stored = ""
	}
	return s.file.SetProjectDir(stored)
}
