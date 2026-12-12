package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// parseFiles normalizes path aliases, scalar requests and optional line bounds before dispatching
// a read batch.
func parseFiles(args json.RawMessage) ([]fileRequest, error) {
	var input any
	if err := json.Unmarshal(args, &input); err != nil {
		return nil, err
	}
	if obj, ok := input.(map[string]any); ok {
		for _, key := range []string{"files", "file_paths", "paths"} {
			if v, ok := obj[key]; ok {
				input = v
				break
			}
		}
	}
	entries, ok := input.([]any)
	if !ok {
		entries = []any{input}
	}
	var normalized []map[string]any
	for _, v := range entries {
		if path, ok := v.(string); ok {
			normalized = append(normalized, map[string]any{"path": path})
			continue
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("expected file path or file request")
		}
		if len(normalized) > 0 && orphanRange(obj, normalized[len(normalized)-1]) {
			for k, v := range obj {
				normalized[len(normalized)-1][k] = v
			}
			continue
		}
		normalized = append(normalized, obj)
	}
	var result []fileRequest
	for _, obj := range normalized {
		var file fileRequest
		var found bool
		for _, key := range []string{"path", "file_path", "filePath"} {
			if file.Path, found = obj[key].(string); found {
				break
			}
		}
		if !found {
			return nil, errors.New("missing file path")
		}
		for key, dst := range map[string]**int{"start_line": &file.Start, "end_line": &file.End} {
			if v := obj[key]; v != nil {
				n, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
				if err != nil || n < 1 || math.Trunc(n) != n || n >= float64(math.MaxInt) {
					return nil, fmt.Errorf("%s must be a positive integer", key)
				}
				i := int(n)
				*dst = &i
			}
		}
		result = append(result, file)
	}
	return result, nil
}

// orphanRange recognizes a range-only entry that can extend the preceding path without overwriting
// bounds already supplied.
func orphanRange(obj, prev map[string]any) bool {
	if len(obj) == 0 || prev["path"] == nil {
		return false
	}
	for key := range obj {
		if key != "start_line" && key != "end_line" {
			return false
		}
		if _, exists := prev[key]; exists {
			return false
		}
	}
	return true
}
