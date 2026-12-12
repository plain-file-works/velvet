package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// editor defines the file creation and editing operations.
var editor = Tool{
	Type: "function", Name: "editor",
	Description: "An editor for controlled filesystem edits on the text file at the provided path. Provide `insert_line` to insert `new_text` at a specific line number. Otherwise, the tool replaces `old_text` with `new_text`, or creates the file with `new_text` if file does not exist. Use this tool for making small, precise edits to existing files or creating new files over shell commands. If several edits to different files or non-overlapping regions are already known, emit multiple editor tool calls in the same response instead of serializing them across turns.",
	Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "The absolute path for the action to be performed on",
      "minLength": 1
    },
    "old_text": {
      "type": "string",
      "description": "Exact text to replace (must match exactly once). Omit this when creating a missing file or inserting via insert_line. Keep this at or below 6000 characters when possible; larger payloads should be split across multiple tool calls to avoid timeouts."
    },
    "new_text": {
      "type": "string",
      "description": "The new content to write when creating a missing file, the replacement text for edits, or the inserted text when insert_line is provided. Keep this at or below 6000 characters when possible; for large edits, use multiple calls with small chunks of old_text and new_text to iteratively edit the file."
    },
    "insert_line": {
      "type": [
        "integer",
        "null"
      ],
      "description": "Optional positive one-based boundary line. When provided, the tool inserts new_text before that line instead of performing a replacement edit; use line_count + 1 to append at EOF."
    }
  },
  "required": [
    "path",
    "new_text"
  ],
  "additionalProperties": false,
  "description": "Edit a text file by replacing old_text with new_text, create the file with new_text if it does not exist, or insert new_text at insert_line when insert_line is provided. Prefer using this tool for file edits over shell commands. IMPORTANT: large edits can time out, so use small chunks and multiple calls when possible."
}`),
	Run: runEditor,
}

// editorInput distinguishes missing required strings from valid empty replacement text.
type editorInput struct {
	Path string          `json:"path"`
	Old  *string         `json:"old_text"`
	New  *string         `json:"new_text"`
	Line json.RawMessage `json:"insert_line"`
}

// editorLine follows numeric coercion for ordinary JSON numbers and stringified line numbers.
// Non-positive integers are validated against the file's actual insertion boundaries.
func editorLine(raw json.RawMessage) (float64, bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, false, err
	}
	var n float64
	switch val := v.(type) {
	case float64:
		n = val
	case bool:
		// Numeric coercion maps true to one, with false using the zero value.
		if val {
			n = 1
		}
	case string:
		s := strings.TrimSpace(val)
		if s != "" {
			var err error
			// Preserve explicit hexadecimal, binary, and octal string input.
			if len(s) > 2 && s[0] == '0' && strings.ContainsRune("xXbBoO", rune(s[1])) {
				var u uint64
				u, err = strconv.ParseUint(s, 0, 64)
				n = float64(u)
			} else {
				n, err = strconv.ParseFloat(s, 64)
			}
			if err != nil {
				return 0, false, errors.New("insert_line must be an integer")
			}
		}
	default:
		return 0, false, errors.New("insert_line must be an integer")
	}
	// A line boundary must be a finite integer before checking the file range.
	if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
		return 0, false, errors.New("insert_line must be an integer")
	}
	return n, true, nil
}

// editorSizeError measures each argument independently using JavaScript string length.
func editorSizeError(name, text string) error {
	const limit = 6000
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	if n <= limit {
		return nil
	}
	return fmt.Errorf("Editor input too large: %s was %d characters, exceeding the recommended limit of %d. Split the edit into smaller tool calls so later tool calls are less likely to be truncated or time out.", name, n, limit)
}

// runEditor produces a single operation result and never retries a write.
func runEditor(parent context.Context, dir string, args json.RawMessage) (Result, error) {
	var in editorInput
	if err := json.Unmarshal(args, &in); err != nil {
		return Result{}, err
	}
	if in.Path == "" || in.New == nil {
		return Result{}, errors.New("editor requires path and new_text")
	}
	line, insert, err := editorLine(in.Line)
	if err != nil {
		return Result{}, err
	}
	action := "edit"
	if insert {
		action = "insert"
	}
	op := operation{Query: action + ":" + in.Path}
	if in.Old != nil {
		err = editorSizeError("old_text", *in.Old)
	}
	if err == nil {
		err = editorSizeError("new_text", *in.New)
	}
	if err != nil {
		op.Error = err.Error()
	} else {
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		op.Result, err = editFile(ctx, dir, in, line, insert)
		if err != nil {
			op.Error = "Editor operation failed: " + err.Error()
		} else {
			op.Success = true
		}
	}
	b, err := json.Marshal(op)
	return Result{Text: string(b)}, err
}

// editorPath accepts absolute paths and checks relative paths for lexical escapes.
func editorPath(dir, path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(root, path)
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("Path must stay within cwd: %s", path)
	}
	return full, nil
}

// editFile preserves an existing file's EOL convention and mode. Missing files are created only
// for non-insert calls; O_EXCL prevents a racing creator from being silently overwritten.
func editFile(ctx context.Context, dir string, in editorInput, line float64, insert bool) (string, error) {
	path, err := editorPath(dir, in.Path)
	if err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	_, err = os.Stat(path)
	// Only replacement-style input can create a missing file. Exclusive
	// creation protects a file that appears after the existence check.
	if errors.Is(err, os.ErrNotExist) && !insert {
		if err = os.MkdirAll(filepath.Dir(path), 0777); err != nil {
			return "", err
		}
		if err = ctx.Err(); err != nil {
			return "", err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
		if err != nil {
			return "", err
		}
		_, err = f.WriteString(*in.New)
		closeErr := f.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "File created successfully at: " + path, nil
	}
	if err != nil {
		return "", err
	}
	if !insert && in.Old == nil {
		return "", fmt.Errorf("%s already exists, but `old_text` was omitted. To edit an existing file, set `old_text` to the exact text in the file that `new_text` should replace (read the file first if needed). To insert instead, provide `insert_line`. Do not re-send this call unchanged.", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	content, _, err := transform.String(unicode.UTF8.NewDecoder(), string(data))
	if err != nil {
		return "", err
	}
	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	var updated, result string
	if insert {
		lines := editorLines(content)
		// One-based insertion boundaries include the slot after the final line.
		maxLine := len(lines) + 1
		if line < 1 || line > float64(maxLine) {
			return "", fmt.Errorf("Invalid insert_line: %s. insert_line must be a positive one-based boundary line in the range 1-%d. Use %d to append at EOF.", strconv.FormatFloat(line, 'f', -1, 64), maxLine, maxLine)
		}
		i := int(line) - 1
		updated = strings.Join(slices.Insert(lines, i, editorLines(*in.New)...), eol)
		result = fmt.Sprintf("Inserted content at line %d in %s.", int(line), path)
	} else {
		old := strings.Join(editorLines(*in.Old), eol)
		if old == "" || !strings.Contains(content, old) {
			return "", fmt.Errorf("No replacement performed: text not found in %s.", path)
		}
		// Multiple matches require more context before the edit is unambiguous.
		if strings.Count(content, old) > 1 {
			return "", fmt.Errorf("No replacement performed: multiple occurrences of text found in %s.", path)
		}
		updated = strings.Replace(content, old, strings.Join(editorLines(*in.New), eol), 1)
		result = "Edited " + path + "\n" + editorDiff(content, updated)
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.WriteFile(path, []byte(updated), 0666); err != nil {
		return "", err
	}
	return result, nil
}

// editorLines preserves the trailing empty line, so callers can insert at that boundary.
func editorLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

// editorDiff removes the shared prefix and suffix and divides the 200-line budget between
// removals and additions; spare capacity from a shorter side goes to the longer side.
func editorDiff(before, after string) string {
	old, newLines := editorLines(before), editorLines(after)
	start := 0
	for start < len(old) && start < len(newLines) && old[start] == newLines[start] {
		start++
	}
	endOld, endNew := len(old), len(newLines)
	for endOld > start && endNew > start && old[endOld-1] == newLines[endNew-1] {
		endOld--
		endNew--
	}
	removed, added := endOld-start, endNew-start
	const budget = 200
	// Give removals up to half the window, plus any space additions cannot use.
	// Additions then use the remaining space, including unused removal capacity.
	showOld := min(removed, max((budget+1)/2, budget-added))
	showNew := min(added, budget-showOld)
	var b strings.Builder
	b.WriteString("```diff\n")
	for i := start; i < start+showOld; i++ {
		fmt.Fprintf(&b, "-%d: %s\n", i+1, old[i])
	}
	for i := start; i < start+showNew; i++ {
		fmt.Fprintf(&b, "+%d: %s\n", i+1, newLines[i])
	}
	if showOld < removed || showNew < added {
		fmt.Fprintf(&b, "... diff truncated (%d more removed, %d more added lines) ...\n", removed-showOld, added-showNew)
	}
	b.WriteString("```")
	return b.String()
}
