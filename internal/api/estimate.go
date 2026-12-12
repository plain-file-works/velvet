package api

import (
	"bytes"
	"regexp"
	"unicode/utf16"
)

// Data URLs carry encoded bytes whose length does not measure vision tokens.
var imageURL = regexp.MustCompile(`"image_url"\s*:\s*"data:[^"]*"`)

// EstimateText uses three UTF-16 units per token. Adding two before division rounds up.
func EstimateText(p []byte) int {
	chars := 0
	for _, r := range string(p) {
		chars += utf16.RuneLen(r)
	}
	return max(1, (chars+2)/3)
}

// EstimatedImageTokens is the existing flat cost of an image in a model request.
const EstimatedImageTokens = 1600

// EstimateJSON counts JSON framing and applies the existing flat estimate to image data URLs.
func EstimateJSON(p []byte) int {
	if !bytes.Contains(p, []byte(`"image_url"`)) {
		return EstimateText(p)
	}
	last, total := 0, 0
	for _, span := range imageURL.FindAllIndex(p, -1) {
		// Count ordinary JSON normally and charge 1600 tokens for each embedded image.
		total += EstimateText(p[last:span[0]]) + EstimatedImageTokens
		last = span[1]
	}
	return total + EstimateText(p[last:])
}
