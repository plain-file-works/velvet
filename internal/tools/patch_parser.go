package tools

import (
	"context"
	"fmt"
	"golang.org/x/text/unicode/norm"
	"strings"
	"unicode"
	"unicode/utf16"
)

// patchParser accumulates match penalties and unmatched hunks across files.
type patchParser struct {
	ctx      context.Context
	lines    []string
	i, fuzz  int
	warnings []string
}

// patchChunk describes one edit at an index in the original snapshot, before earlier edits shift line positions.
type patchChunk struct {
	index, remove int
	insert        []string
}

// actionBoundary detects a new file directive or end marker so an individual hunk cannot consume the next action.
func actionBoundary(s string) bool {
	return hasPrefix(s, end, strings.TrimSpace(add), strings.TrimSpace(del), strings.TrimSpace(update))
}

// JavaScript trim includes BOM and excludes the NEL control character.
func jsSpace(r rune) bool { return r == '\ufeff' || (unicode.IsSpace(r) && r != '\u0085') }

// jsTrim applies the same whitespace definition as the JavaScript patch parser.
func jsTrim(s string) string { return strings.TrimFunc(s, jsSpace) }

var punctuation = strings.NewReplacer("‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "−", "-", "“", "\"", "”", "\"", "„", "\"", "«", "\"", "»", "\"", "‘", "'", "’", "'", "‛", "'", "\u00a0", " ", "\u202f", " ")
var unescapePatch = strings.NewReplacer("\\`", "`", "\\'", "'", "\\\"", "\"")

// canonical normalizes equivalent spellings and punctuation for patch matching while leaving the original file text available.
func canonical(s string) string {
	return unescapePatch.Replace(punctuation.Replace(norm.NFC.String(s)))
}

// hunk reads the context and records contiguous insertion/deletion runs in original-line space.
func (p *patchParser) hunk() (old []string, chunks []patchChunk, atEOF bool, err error) {
	var removed int
	var inserted []string
	// flush emits a consecutive run of insertions and deletions at the original starting line.
	flush := func() {
		if removed > 0 || len(inserted) > 0 {
			// old already includes the removed lines, so subtract their count
			// to recover the start of the edit in old-line coordinates.
			chunks = append(chunks, patchChunk{len(old) - removed, removed, inserted})
			removed = 0
			inserted = nil
		}
	}
	for {
		line := p.lines[p.i]
		if line == "" || actionBoundary(line) || hasPrefix(line, "@@", eof) || line == "***" {
			break
		}
		if strings.HasPrefix(line, "***") {
			return nil, nil, false, fmt.Errorf("Invalid line: %s", line)
		}
		p.i++
		switch line[0] {
		case '+':
			inserted = append(inserted, line[1:])
		case '-':
			old = append(old, line[1:])
			removed++
		default:
			flush()
			old = append(old, strings.TrimPrefix(line, " "))
		}
	}
	flush()
	if p.lines[p.i] == eof {
		p.i++
		atEOF = true
	}
	return
}

// updateFile resolves every hunk against the original snapshot. Later hunks start after the
// preceding match; materialization is deferred so a failed hunk cannot write a partial edit.
func (p *patchParser) updateFile(name, content string) (string, error) {
	lines := strings.Split(content, "\n")
	start := 0
	var changes []patchChunk
	for !actionBoundary(p.lines[p.i]) && !strings.HasPrefix(p.lines[p.i], eof) {
		before := p.i
		line := p.lines[p.i]
		anchor, hasAnchor := strings.CutPrefix(line, "@@ ")
		if hasAnchor || line == "@@" {
			p.i++
		} else if start != 0 {
			return "", fmt.Errorf("Invalid Line:\n%s", line)
		}
		if a := canonical(jsTrim(anchor)); a != "" {
			for i := start; i < len(lines); i++ {
				raw := canonical(lines[i])
				if raw == a || canonical(jsTrim(lines[i])) == a {
					if raw != a {
						p.fuzz++
					}
					start = i + 1
					break
				}
			}
		}
		old, chunks, atEOF, err := p.hunk()
		if err != nil {
			return "", err
		}
		if p.i == before {
			return "", fmt.Errorf("Invalid Line:\n%s", line)
		}
		idx, fuzz, similarity, err := matchPatch(p.ctx, lines, old, start, atEOF)
		if err != nil {
			return "", err
		}
		// Keep unmatched hunks in the report while applying independently
		// matched hunks from the same snapshot.
		if idx < 0 {
			contextText := strings.Join(old, "\n")
			units := utf16.Encode([]rune(contextText))
			if len(units) > 200 {
				contextText = string(utf16.Decode(units[:200])) + "..."
			}
			msg := fmt.Sprintf("%s: hunk %d: Could not find matching context (similarity: %.2f). Chunk skipped.", name, len(changes)+1, similarity)
			if contextText != "" {
				msg += "\nContext:\n" + contextText
			}
			p.warnings = append(p.warnings, msg)
			continue
		}
		p.fuzz += fuzz
		for _, c := range chunks {
			c.index += idx
			changes = append(changes, c)
		}
		start = idx + len(old)
	}
	var result []string
	cursor := 0
	for _, c := range changes {
		if c.index > len(lines) {
			return "", fmt.Errorf("%s: chunk.origIndex %d > lines.length %d", name, c.index, len(lines))
		}
		if cursor > c.index {
			return "", fmt.Errorf("%s: currentIndex %d > chunk.origIndex %d", name, cursor, c.index)
		}
		result = append(result, lines[cursor:c.index]...)
		result = append(result, c.insert...)
		cursor = c.index + c.remove
	}
	result = append(result, lines[min(cursor, len(lines)):]...)
	return strings.Join(result, "\n"), nil
}

// similarity computes normalized Levenshtein similarity in JavaScript UTF-16 code units.
// It keeps one row and the previous diagonal cell to bound memory by the shorter input.
func similarity(ctx context.Context, a, b string) (float64, error) {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y) == 0 {
		return 1, nil
	}
	// Use the shorter string as the row width so matching needs less memory.
	row := make([]int, len(x)+1)
	for j := range row {
		row[j] = j
	}
	for i, v := range y {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		diag := row[0]
		row[0] = i + 1
		for j, w := range x {
			above := row[j+1]
			if v == w {
				row[j+1] = diag
			} else {
				// Each alternative pays for one substitution, insertion, or deletion.
				row[j+1] = 1 + min(diag, row[j], above)
			}
			diag = above
		}
	}
	// Scale edit distance by the longer string to express similarity from zero to one.
	return float64(len(y)-row[len(x)]) / float64(len(y)), nil
}

// matchPatch tries matching passes in order and selects the first acceptable approximate match.
func matchPatch(ctx context.Context, lines, old []string, start int, atEOF bool) (int, int, float64, error) {
	if len(old) == 0 {
		return start, 0, 1, nil
	}
	best := 0.0
	// key normalizes a span with the whitespace policy for the current matching pass.
	key := func(part []string, pass int) string {
		v := make([]string, len(part))
		for i, s := range part {
			switch pass {
			case 1:
				s = strings.TrimRightFunc(s, jsSpace)
			case 100:
				s = jsTrim(s)
			}
			v[i] = s
		}
		return canonical(strings.Join(v, "\n"))
	}
	// find searches from a given line, trying exact and whitespace-normalized matches before similarity matching.
	find := func(from int) (int, int, float64, error) {
		// The pass values also record the match penalty. The final pass allows
		// edit-distance matching using the patch format's compatibility threshold.
		for _, pass := range []int{0, 1, 100, 1000} {
			want := key(old, pass)
			for i := from; i < len(lines); i++ {
				if err := ctx.Err(); err != nil {
					return -1, 0, 0, err
				}
				// Array.slice interprets a negative start relative to the end of the array.
				lo := i
				if lo < 0 {
					lo = max(0, len(lines)+lo)
				}
				hi := min(len(lines), i+len(old))
				part := lines[lo:max(lo, hi)]
				got := key(part, pass)
				if got == want {
					return i, pass, 1, nil
				}
				if pass == 1000 {
					s, err := similarity(ctx, got, want)
					if err != nil {
						return -1, 0, 0, err
					}
					if s >= 0.66 {
						return i, pass, s, nil
					}
					best = max(best, s)
				}
			}
		}
		return -1, 0, best, nil
	}
	if atEOF {
		// Try the exact EOF position first. Penalize a match elsewhere so the
		// report can distinguish a hunk whose EOF anchor could not be honored.
		i, f, s, err := find(len(lines) - len(old))
		if err != nil || i != -1 {
			return i, f, s, err
		}
		i, f, s, err = find(start)
		return i, f + 10000, s, err
	}
	return find(start)
}
