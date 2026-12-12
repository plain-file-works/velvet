package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
)

// readFiles defines the file reader and its range parameters.
var readFiles = Tool{
	Type: "function", Name: "read_files",
	Description: "Read the content of text or image files at the provided absolute paths, or return only an inclusive one-based line range when start_line/end_line are provided on the same file entry as its path. When you already know multiple files you need, read them together in one call, and call this tool in the same response as other independent tool calls. Each read returns at most 2000 lines / ~47k characters; longer files report their total line count, page through them with start_line/end_line on that file's entry. Binary files that are not image and large files are not supported. Returns file contents or error messages for each path. ",
	Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "files": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "path": {
            "type": "string",
            "description": "The absolute path of a text file to read content from"
          },
          "start_line": {
            "type": [
              "integer",
              "null"
            ],
            "minimum": 1,
            "description": "Optional one-based starting line number to read from; use null or omit for the start of the file"
          },
          "end_line": {
            "type": [
              "integer",
              "null"
            ],
            "minimum": 1,
            "description": "Optional one-based ending line number to read through; use null or omit to read to the end of the file or the read cap, whichever comes first"
          }
        },
        "required": [
          "path"
        ],
        "additionalProperties": false,
        "description": "A file read request with optional inclusive one-based line bounds. Always include path; start_line/end_line must be on the same object as the path they apply to, never in a separate array element"
      },
      "description": "Array of file read requests; each element is one file and must include path. Omit start_line/end_line or set them to null to read from the start; provide integers on the same object as the path to return only that inclusive one-based line range — never emit a range as its own array element. Reads are capped, so page through long files with start_line/end_line. Prefer this tool over running terminal command to get file content for better performance and reliability."
    }
  },
  "required": [
    "files"
  ],
  "additionalProperties": false
}`),
	Run: runReadFiles,
}

// Limits apply to file size and the portion returned to the model.
const (
	maxTextBytes    = 100_000_000
	maxReadLines    = 2_000
	maxLineChars    = 2_000
	maxOutputChars  = 48_000
	maxUnrangedScan = 50_000
)

// fileRequest specifies a path and optional inclusive, one-based line bounds. Nil bounds select
// the default window.
type fileRequest struct {
	Path  string `json:"path"`
	Start *int   `json:"start_line"`
	End   *int   `json:"end_line"`
}

// runReadFiles reads entries concurrently and returns results in request order, with image bytes
// kept separately for archival.
func runReadFiles(ctx context.Context, dir string, args json.RawMessage) (Result, error) {
	requests, err := parseFiles(args)
	if err != nil {
		return Result{}, err
	}
	results := make([]operation, len(requests))
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var pending sync.WaitGroup
	for i, file := range requests {
		// Read one requested file into its original position in the result batch.
		pending.Go(func() { results[i] = readOne(ctx, dir, file) })
	}
	pending.Wait()
	var images []Image
	for i := range results {
		if results[i].image != nil {
			images = append(images, *results[i].image)
		}
	}
	data, err := json.Marshal(results)
	return Result{Text: string(data), Images: images}, err
}

// operation represents one query's model-visible outcome; image carries optional bytes outside its
// JSON representation.
type operation struct {
	Query   string `json:"query"`
	Result  string `json:"result"`
	Error   string `json:"error,omitempty"`
	Success bool   `json:"success"`
	image   *Image
}

// readOne applies the per-file timeout and converts validation and read failures into individual
// batch results.
func readOne(ctx context.Context, dir string, file fileRequest) operation {
	query := file.Path
	if file.Start != nil || file.End != nil {
		start, end := "1", "EOF"
		if file.Start != nil {
			start = strconv.Itoa(*file.Start)
		}
		if file.End != nil {
			end = strconv.Itoa(*file.End)
		}
		query += ":" + start + "-" + end
	}
	op := operation{Query: query}
	if file.Start != nil && file.End != nil && *file.Start > *file.End {
		op.Error = fmt.Sprintf("Invalid file range: start_line must be less than or equal to end_line (received start_line: %d, end_line: %d)", *file.Start, *file.End)
		return op
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	text, img, err := readFile(ctx, dir, file)
	if err != nil {
		op.Error = "Error reading file: " + err.Error()
		return op
	}
	op.Success = true
	op.Result = text
	op.image = img
	return op
}

var imageTypes = map[string]string{".gif": "image/gif", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp"}

// readFile resolves the requested path, opens a regular file and selects image or text handling by
// extension.
func readFile(ctx context.Context, dir string, file fileRequest) (string, *Image, error) {
	if strings.HasPrefix(file.Path, "cline://") {
		return "", nil, errors.New("Cache not found. Make a new tool call for the latest result again if needed. DO NOT repeat side-effecting actions to recover output.")
	}
	path := file.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		// macOS screenshot names can contain narrow no-break spaces.
		normalize := func(s string) string {
			// Map alternate whitespace to spaces for the fallback filename comparison.
			return strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) {
					return ' '
				}
				return r
			}, s)
		}
		entries, _ := os.ReadDir(filepath.Dir(path))
		wanted := normalize(filepath.Base(path))
		for _, entry := range entries {
			if normalize(entry.Name()) == wanted {
				path = filepath.Join(filepath.Dir(path), entry.Name())
				break
			}
		}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("Path is not a file: %s", path)
	}
	if mime := imageTypes[strings.ToLower(filepath.Ext(path))]; mime != "" {
		const limit = 10_000_000
		if info.Size() > limit {
			return "", nil, fmt.Errorf("Image file too large: %d bytes (max: %d bytes).", info.Size(), limit)
		}
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return "", nil, err
		}
		if len(data) > limit {
			return "", nil, errors.New("image grew beyond the read limit")
		}
		return "Successfully read image", &Image{Path: file.Path, MIME: mime, Data: data}, nil
	}
	text, err := readText(ctx, f, info, file)
	return text, nil, err
}

// readText enforces the text size limit and derives the inclusive window passed to the streaming
// reader.
func readText(ctx context.Context, f *os.File, info os.FileInfo, file fileRequest) (string, error) {
	if info.Size() > maxTextBytes {
		return "", fmt.Errorf("Text file too large to stream safely: %d bytes (max: %d bytes). Use a targeted command such as sed, grep, head, or tail to inspect specific sections.", info.Size(), maxTextBytes)
	}
	// A supported text file cannot contain more line breaks than bytes.
	// Use that bound plus one as the default inclusive end.
	start, end := 1, maxTextBytes+1
	if file.Start != nil {
		start = *file.Start
	}
	if file.End != nil {
		end = *file.End
	}
	if start < 1 || end < 1 || (file.End != nil && end < start) {
		return "", errors.New("invalid inclusive line range")
	}
	// Skip the scan when the requested line lies beyond the text size bound.
	if start > maxTextBytes {
		return "", nil
	}
	return readWindow(ctx, io.LimitReader(f, info.Size()), start, end, file.End == nil)
}

// Consume even very long lines incrementally, retaining only their visible prefix.
func readWindow(ctx context.Context, src io.Reader, start, end int, openEnd bool) (string, error) {
	reader := bufio.NewReader(src)
	// Budget for the widest line number in the window and the " | " separator.
	prefix := len(strconv.Itoa(min(end, start+maxReadLines-1))) + 3
	var lines []string
	var total, used int
	capped, approx := false, false
	for total < end {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var line strings.Builder
		units := 0
		hasLine := false
		// Count earlier or excluded lines without allocating their text.
		capture := total+1 >= start && !capped && len(lines) < maxReadLines
		for {
			r, _, err := reader.ReadRune()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", err
			}
			hasLine = true
			if r == '\n' {
				break
			}
			if r == '\r' {
				// Count CRLF once and also accept standalone CR as a line boundary.
				if next, _ := reader.Peek(1); len(next) > 0 && next[0] == '\n' {
					reader.Discard(1)
				}
				break
			}

			if capture && units <= maxLineChars {
				units += utf16.RuneLen(r)
				if units <= maxLineChars {
					line.WriteRune(r)
				}
			}
		}
		if !hasLine {
			break
		}
		total++
		// Bound work on an open-ended read once the display window is full.
		// The footer marks the resulting line count as a lower bound.
		if openEnd && capped && total >= start+maxUnrangedScan-1 {
			approx = true
			break
		}
		if total < start || capped {
			continue
		}
		if len(lines) >= maxReadLines {
			capped = true
			continue
		}
		if units > maxLineChars {
			const suffix = " [line truncated]"
			line.WriteString(suffix)
			units = maxLineChars + len(suffix)
		}
		// Charge the visible text, its line-number prefix, and one newline.
		// Admit the first line so a nonempty range can still produce content.
		cost := units + prefix + 1
		if used+cost > maxOutputChars && len(lines) > 0 {
			capped = true
			continue
		}
		used += cost
		lines = append(lines, line.String())
	}
	var out strings.Builder
	// Convert the window's length back to an inclusive source line number.
	last := start + len(lines) - 1
	width := len(strconv.Itoa(last))
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "%*d | %s", width, start+i, line)
	}
	if len(lines) > 0 && last < total {
		count := strconv.Itoa(total)
		if approx {
			count += "+ lines"
		}
		fmt.Fprintf(&out, "\n\n[Showing lines %d-%d of %s. Use start_line/end_line to read other sections.]", start, last, count)
	}
	return out.String(), nil
}
