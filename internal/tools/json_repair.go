package tools

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/wokito/jsonrepair-go"
)

// RepairArguments repairs invalid JSON for a registered tool before its
// arguments are shown or executed. It returns the original input on failure.
func RepairArguments(name, input string) string {
	text := strings.TrimLeftFunc(input, jsSpace)
	// Valid JSON may still fail the tool's schema. Leave that to the handler.
	if !(strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")) || json.Valid([]byte(input)) {
		return input
	}
	for _, tool := range Available {
		if tool.Name == name {
			return repairArgumentText(input, text)
		}
	}
	return input
}

// repairArgumentText tries the general parser and then the single-value fallback.
func repairArgumentText(original, text string) string {
	// A recovered closing quote would hide a value cut short by the model.
	if !hasUnterminatedString(text) {
		if repaired, err := jsonrepair.JSONRepair(text); err == nil {
			var compact bytes.Buffer
			if json.Compact(&compact, []byte(repaired)) == nil {
				if compact.Bytes()[0] == '"' {
					return original
				}
				return compact.String()
			}
		}
	}
	// The fallback quotes a complete bare value verbatim, including any
	// literal quote characters in its contents.
	if repaired := repairBareToolValue(text); repaired != "" {
		return repaired
	}
	return original
}

// hasUnterminatedString detects an open single or double quote, ignoring
// escaped delimiters and quotes inside a string of the other kind.
func hasUnterminatedString(text string) bool {
	var quote byte
	escaped := false
	for i := range len(text) {
		ch := text[i]
		switch {
		case escaped:
			escaped = false
		case ch == '\\':
			escaped = true
		case ch == quote:
			quote = 0
		case quote == 0 && (ch == '"' || ch == '\''):
			quote = ch
		}
	}
	return quote != 0
}

// This whitespace set matches JavaScript's regular-expression \s.
const jsWhitespace = `[\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]*`

// bareToolValue matches a quoted property name followed by a complete bare value.
var bareToolValue = regexp.MustCompile(`(?s)^\{` + jsWhitespace + `"([\w.$-]+)"` +
	jsWhitespace + ":" + jsWhitespace + `(.+?)` + jsWhitespace + `\}$`)

// repairBareToolValue quotes a raw string value without interpreting its contents.
// Structured values and recognized literals still belong to the JSON parser.
func repairBareToolValue(text string) string {
	match := bareToolValue.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	value := jsTrim(match[2])
	if value == "" || strings.ContainsRune("\"{[", rune(value[0])) ||
		value == "true" || value == "false" || value == "null" || finiteJSNumber(value) {
		return ""
	}
	encoded, _ := json.Marshal(map[string]string{match[1]: value})
	return string(encoded)
}

// finiteJSNumber matches finite decimal and non-decimal literals accepted by
// JavaScript's Number conversion, which the bare-value fallback leaves alone.
func finiteJSNumber(value string) bool {
	if strings.ContainsRune(value, '_') {
		return false
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0o") || strings.HasPrefix(lower, "0b") {
		integer, ok := new(big.Int).SetString(value, 0)
		if !ok {
			return false
		}
		number, _ := integer.Float64()
		return !math.IsInf(number, 0)
	}
	number, err := strconv.ParseFloat(value, 64)
	return err == nil && !strings.ContainsAny(value, "pP") && !math.IsInf(number, 0) && !math.IsNaN(number)
}
