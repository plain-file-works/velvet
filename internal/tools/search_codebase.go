package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

const (
	maxSearchMatches = 100
	maxSearchChars   = 48_000
	maxRGChars       = 10 * 1024 * 1024
)

// searchCodebase defines the regular expression search tool.
var searchCodebase = Tool{
	Type: "function", Name: "search_codebase",
	Description: "Perform regex pattern searches across the codebase. " +
		"Supports multiple parallel searches. When several search patterns could be useful and do not depend on each other, run them together in one call, and call this tool in the same response as other independent tool calls. " +
		"Use for finding code patterns, function definitions, class names, imports, etc. " +
		"Output beyond ~48k characters per query is middle-truncated; narrow patterns beat broad ones.",
	Parameters: json.RawMessage(`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"string"},"description":"Array of regex search queries to execute"}},"required":["queries"],"additionalProperties":false}`),
	Run:        runSearch,
}

// searchQueries normalizes the advertised queries array and the shorthand string and array forms
// accepted by the executor.
func searchQueries(raw json.RawMessage) ([]string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	if obj, ok := v.(map[string]any); ok {
		v = obj["queries"]
	}
	if s, ok := v.(string); ok {
		return []string{s}, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("expected a query string or an array of strings")
	}
	queries := make([]string, len(list))
	for i, item := range list {
		q, ok := item.(string)
		if !ok {
			return nil, errors.New("expected a regex string")
		}
		queries[i] = q
	}
	return queries, nil
}

// runSearch executes independent patterns concurrently while keeping each result or failure at the
// original query index.
func runSearch(ctx context.Context, dir string, args json.RawMessage) (Result, error) {
	queries, err := searchQueries(args)
	if err != nil {
		return Result{}, err
	}
	ops := make([]operation, len(queries))
	var group sync.WaitGroup
	for i, q := range queries {
		// Search one pattern and store either its formatted matches or its error at the input index.
		group.Go(func() {
			text, err := searchRG(ctx, dir, q)
			op := operation{Query: q, Result: text, Success: err == nil}
			if err != nil {
				op.Error = "Search failed: " + err.Error()
			}
			ops[i] = op
		})
	}
	group.Wait()
	b, err := json.Marshal(ops)
	return Result{Text: string(b)}, err
}

// Keep the chunk that crosses the output limit and drain subsequent chunks.
type rgOutput struct {
	buf   bytes.Buffer
	units int
}

// Write buffers ripgrep JSON output up to the upstream UTF-16 cutoff and consumes further pipe
// writes without retaining them.
func (o *rgOutput) Write(p []byte) (int, error) {
	if o.units <= maxRGChars {
		for _, r := range string(p) {
			o.units += utf16.RuneLen(r)
		}
		return o.buf.Write(p)
	}
	return len(p), nil
}

// searchRG runs a case-insensitive ripgrep search with a five-second deadline; the caller's
// context can cancel it earlier.
func searchRG(parent context.Context, dir, query string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	// End option parsing so a pattern such as "-foo" cannot select the -f option.
	cmd := exec.CommandContext(ctx, "rg", "--json", "--context=2", "--max-count=1", "-i", "--", query)
	cmd.Dir = dir
	var output rgOutput
	cmd.Stdout = &output
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil {
		text, found, err := formatRG(query, output.buf.Bytes())
		if err != nil || found {
			return text, err
		}
		err = errors.New("no complete ripgrep match in captured output")
	}
	return searchFallback(query, err)
}

// searchFallback handles ripgrep's no-match status and reports other failures until the secondary
// regex engine is implemented.
func searchFallback(query string, err error) (string, error) {
	// TODO: implement the manual regex fallback.
	var status *exec.ExitError
	if errors.As(err, &status) {
		// Status 1 is ripgrep's documented no-match result, not a search failure.
		if status.ExitCode() == 1 {
			return "No results found for pattern: " + query, nil
		}
		return "", fmt.Errorf("ripgrep: %w (check pattern syntax); regex fallback unavailable", err)
	}
	return "", fmt.Errorf("ripgrep: %w", err)
}

// formatRG consumes complete JSON events, returning formatted matches and whether any were found.
// A partial final event is discarded.
func formatRG(query string, data []byte) (string, bool, error) {
	var blocks [][]string
	var lastLine int
	for len(blocks) < maxSearchMatches {
		line, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok {
			break
		}
		data = rest
		var ev struct {
			Type string
			Data struct {
				Path, Lines struct{ Text *string }
				Line        int `json:"line_number"`
				Submatches  []struct{ Start int }
			}
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return "", false, err
		}
		switch ev.Type {
		case "match":
			if len(ev.Data.Submatches) == 0 {
				continue
			}
			path := "undefined"
			if ev.Data.Path.Text != nil {
				path = *ev.Data.Path.Text
			}
			lastLine = ev.Data.Line
			// Ripgrep reports a zero-based byte offset. Display a one-based column.
			blocks = append(blocks, []string{fmt.Sprintf("%s:%d:%d", path, lastLine, ev.Data.Submatches[0].Start+1)})
		case "context":
			// Attach context to the last collected match; leading context is skipped.
			if len(blocks) == 0 {
				continue
			}
			prefix := " "
			if ev.Data.Line == lastLine {
				prefix = ">"
			}
			text := ""
			if ev.Data.Lines.Text != nil {
				text = *ev.Data.Lines.Text
			}
			i := len(blocks) - 1
			blocks[i] = append(blocks[i], fmt.Sprintf("%s %d: %s", prefix, ev.Data.Line, text))
		}
	}
	if len(blocks) == 0 {
		return "", false, nil
	}
	suffix := "s"
	if len(blocks) == 1 {
		suffix = ""
	}
	lines := []string{fmt.Sprintf("Found %d result%s for pattern: %s", len(blocks), suffix, query), ""}
	for _, block := range blocks {
		lines = append(lines, block...)
		lines = append(lines, "")
	}
	if len(blocks) == maxSearchMatches {
		lines = append(lines, fmt.Sprintf("(Showing first %d results. Refine your search for more specific results.)", maxSearchMatches))
	}
	return capSearchOutput(strings.Join(lines, "\n")), true, nil
}

// capSearchOutput preserves both ends of long results and reports the original length in UTF-16
// code units.
func capSearchOutput(text string) string {
	// A string with few enough UTF-8 bytes also fits the UTF-16 limit.
	if len(text) <= maxSearchChars {
		return text
	}
	units := utf16.Encode([]rune(text))
	if len(units) <= maxSearchChars {
		return text
	}
	// Divide the visible budget between both ends, rounding the prefix up.
	head := (maxSearchChars + 1) / 2
	tail := max(1, maxSearchChars-head)
	return fmt.Sprintf("%s\n[... search output truncated: %d chars total. Narrow the pattern or scope to view the elided matches ...]\n%s", string(utf16.Decode(units[:head])), len(units), string(utf16.Decode(units[len(units)-tail:])))
}
