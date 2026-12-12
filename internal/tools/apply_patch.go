package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/text/encoding/unicode"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// applyPatch defines the freeform patch tool.
var applyPatch = Tool{Type: "function", Name: "apply_patch", Description: "Use `apply_patch` to edit files with the canonical freeform patch grammar. Pass the patch text directly as the `input` string. Prefer the exact format below:\n\n*** Begin Patch\n*** Update File: path/to/file.ts\n@@ optional section marker\n [context before]\n-[old line]\n+[new line]\n [context after]\n*** End Patch\n\nSupported actions:\n- `*** Add File: <path>`\n- `*** Update File: <path>`\n- `*** Delete File: <path>`\n- optional `*** Move to: <new path>` immediately after an Update File header\n\nRules:\n- In an Add File section, every file-content line must start with `+`.\n- In an Update section, use context lines plus `-` and `+` lines to describe the change.\n- Use `@@` markers when extra context is needed to disambiguate repeated code blocks.\n- Do not use line numbers; this format is context-based.\n- Prefer sending the patch body directly. Legacy shell wrappers such as `%%bash` and `apply_patch <<\"EOF\"` are accepted for compatibility but are not preferred.\n\nExample:\n\n*** Begin Patch\n*** Update File: src/page.tsx\n@@\n   return (\n     <div>\n       <button onClick={() => console.log(\"clicked\")}>Click me</button>\n+      <button onClick={() => console.log(\"cancel clicked\")}>Cancel</button>\n     </div>\n   );\n }\n*** End Patch", Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "input": {
      "type": "string",
      "minLength": 1,
      "description": "The freeform apply_patch payload in the canonical patch grammar (e.g *** Begin Patch, *** Update File:, @@, and *** End Patch)."
    }
  },
  "required": [
    "input"
  ],
  "additionalProperties": false,
  "description": "Modify or create a text file by applying patches using the canonical apply_patch diff grammar. Prefer sending the patch body directly rather than wrapping it in shell syntax. IMPORTANT: large patches can time out, so use small chunks and multiple calls when possible."
}`), Run: runPatch}

// runPatch accepts both the published object schema and the SDK's legacy bare string.
func runPatch(parent context.Context, dir string, args json.RawMessage) (Result, error) {
	var input string
	if len(args) > 0 && args[0] == '"' {
		if err := json.Unmarshal(args, &input); err != nil {
			return Result{}, err
		}
	} else {
		var v struct{ Input string }
		if err := json.Unmarshal(args, &v); err != nil {
			return Result{}, err
		}
		if v.Input == "" {
			return Result{}, errors.New("apply_patch requires non-empty input")
		}
		input = v.Input
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	result, err := executePatch(ctx, dir, input)
	op := operation{Query: "apply_patch", Result: result, Success: err == nil}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("apply_patch timed out after 30000ms")
		}
		op.Error = "apply_patch failed: " + err.Error()
	}
	b, err := json.Marshal(op)
	return Result{Text: string(b)}, err
}

const (
	begin  = "*** Begin Patch"
	end    = "*** End Patch"
	add    = "*** Add File: "
	update = "*** Update File: "
	del    = "*** Delete File: "
	move   = "*** Move to: "
	eof    = "*** End of File"
)

// normalizedPatch tolerates legacy wrappers without interpreting shell syntax.
func normalizedPatch(s string) ([]string, error) {
	lines := strings.Split(s, "\n")
	first, last := -1, -1
	for i, v := range lines {
		v = strings.TrimSuffix(v, "\r")
		lines[i] = v
		if first < 0 && strings.HasPrefix(v, begin) {
			first = i
		}
		if strings.HasPrefix(v, end) {
			last = i
		}
	}
	if first >= 0 || last >= 0 {
		if first < 0 || last < first {
			return nil, errors.New("Invalid patch text - incomplete sentinels. Try breaking it into smaller patches.")
		}
		return lines[first+1 : last+1], nil
	}
	// wrapper recognizes legacy marker lines removed before parsing the patch body.
	wrapper := func(s string) bool { return hasPrefix(s, "%%bash", "apply_patch", "EOF", "```") }
	for len(lines) > 0 && wrapper(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && wrapper(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return append(lines, end), nil
}

// hasPrefix tests a line against several patch markers so the same boundary check can serve multiple directives.
func hasPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// patchChange is computed in memory before the executor starts writing any file.
type patchChange struct{ kind, path, dest, content string }

// executePatch loads original contents, validates all hunks, then applies actions in order.
func executePatch(ctx context.Context, dir, input string) (string, error) {
	lines, err := normalizedPatch(input)
	if err != nil {
		return "", err
	}
	files := map[string]string{}
	crlf := map[string]bool{}
	for _, markers := range [][]string{{update, del}, {add}} {
		for _, line := range lines {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if !hasPrefix(line, markers...) {
				continue
			}
			_, name, _ := strings.Cut(line, ": ")
			name = jsTrim(name)
			if _, ok := files[name]; ok {
				continue
			}
			path, err := editorPath(dir, name)
			if err != nil {
				return "", err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				if markers[0] == add {
					continue
				}
				return "", fmt.Errorf("File not found: %s", name)
			}
			decoded, err := unicode.UTF8.NewDecoder().Bytes(b)
			if err != nil {
				return "", err
			}
			s := string(decoded)
			crlf[name] = strings.Contains(s, "\r\n")
			files[name] = strings.ReplaceAll(s, "\r\n", "\n")
		}
	}
	p := patchParser{ctx: ctx, lines: lines}
	seen := map[string]bool{}
	var changes []patchChange
	for !strings.HasPrefix(lines[p.i], end) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line := lines[p.i]
		p.i++
		var kind string
		switch {
		case strings.HasPrefix(line, add):
			kind = add
		case strings.HasPrefix(line, update):
			kind = update
		case strings.HasPrefix(line, del):
			kind = del
		default:
			return "", fmt.Errorf("Unknown line while parsing: %s", line)
		}
		name := jsTrim(strings.TrimPrefix(line, kind))
		if seen[name] {
			return "", fmt.Errorf("Duplicate %s for file: %s", map[string]string{add: "add", update: "update", del: "delete"}[kind], name)
		}
		seen[name] = true
		change := patchChange{kind: kind, path: name}
		original, exists := files[name]
		switch kind {
		case add:
			if exists {
				return "", fmt.Errorf("Add File Error: File already exists: %s", name)
			}
			var body []string
			for !actionBoundary(lines[p.i]) {
				v, ok := strings.CutPrefix(lines[p.i], "+")
				if !ok {
					return "", fmt.Errorf("Invalid Add File line (missing '+'): %s", lines[p.i])
				}
				body = append(body, v)
				p.i++
			}
			change.content = strings.Join(body, "\n")
			if runtime.GOOS == "windows" && !strings.Contains(change.content, "\r") {
				change.content = strings.ReplaceAll(change.content, "\n", "\r\n")
			}
		case update:
			if v, ok := strings.CutPrefix(lines[p.i], move); ok {
				change.dest = jsTrim(v)
				p.i++
			}
			change.content, err = p.updateFile(name, original)
			if err != nil {
				return "", err
			}
			if crlf[name] {
				change.content = strings.ReplaceAll(change.content, "\n", "\r\n")
			}
		}
		changes = append(changes, change)
	}
	if len(p.warnings) > 0 {
		plural := ""
		if len(p.warnings) > 1 {
			plural = "s"
		}
		return "", fmt.Errorf("Patch could not be applied because %d hunk%s did not match the current file content.\n%s", len(p.warnings), plural, strings.Join(p.warnings, "\n"))
	}
	// JavaScript Object.entries visits canonical array-index keys before other keys.
	sort.SliceStable(changes, func(i, j int) bool { return patchKeyOrder(changes[i].path) < patchKeyOrder(changes[j].path) })
	touched := []string{"Successfully applied patch to the following files:"}
	for _, ch := range changes {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		source, err := editorPath(dir, ch.path)
		if err != nil {
			return "", err
		}
		label := ch.path
		if ch.kind != del {
			dest := source
			if ch.dest != "" {
				dest, err = editorPath(dir, ch.dest)
				if err != nil {
					return "", err
				}
				label += " -> " + ch.dest
			}
			if ch.kind == add || ch.dest != "" {
				if err = os.MkdirAll(filepath.Dir(dest), 0777); err != nil {
					return "", err
				}
			}
			if err = os.WriteFile(dest, []byte(ch.content), 0666); err != nil {
				return "", err
			}
		}
		if ch.kind == del || ch.dest != "" {
			if err = os.Remove(source); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if ch.kind == del {
				label += ": [deleted]"
			}
		}
		touched = append(touched, label)
	}
	if p.fuzz > 0 {
		touched = append(touched, fmt.Sprintf("Note: Patch applied with fuzz factor %d", p.fuzz))
	}
	return strings.Join(touched, "\n"), nil
}

// patchKeyOrder preserves the upstream write order for patches with numeric filenames.
func patchKeyOrder(name string) uint64 {
	const last = 1<<32 - 1
	n, err := strconv.ParseUint(name, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != name {
		return last
	}
	return n
}
