package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/text/encoding/unicode"
)

// fetchWebContent defines the URL retrieval tool.
var fetchWebContent = Tool{
	Type: "function", Name: "fetch_web_content",
	Description: "Fetch content from URLs and analyze them using the provided prompts. Use for retrieving documentation, API references, or any web content. Each request includes a URL and a prompt describing what information to extract. Fetch independent URLs together in one call, and call this tool in the same response as other independent tool calls.",
	Parameters:  json.RawMessage(`{"type":"object","properties":{"requests":{"type":"array","items":{"type":"object","properties":{"url":{"type":"string","description":"The URL to fetch"},"prompt":{"type":"string","minLength":2,"description":"Analysis prompt for the fetched content"}},"required":["url","prompt"],"additionalProperties":false},"description":"Array of the URLs for the web fetch requests"}},"required":["requests"],"additionalProperties":false}`),
	Run:         runWebFetch,
}

const (
	webTimeout     = 30 * time.Second
	webByteLimit   = 5_000_000
	webOutputLimit = 50_000
)

// runWebFetch validates the entire batch before launching concurrent independent requests.
// Each worker owns a single result slot, preserving input order even when a URL fails.
func runWebFetch(parent context.Context, _ string, args json.RawMessage) (Result, error) {
	var input struct {
		Requests []struct{ URL, Prompt *string }
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return Result{}, err
	}
	if input.Requests == nil {
		return Result{}, errors.New("requests must be an array")
	}
	for _, r := range input.Requests {
		if r.URL == nil || r.Prompt == nil || len(utf16.Encode([]rune(*r.Prompt))) < 2 {
			return Result{}, errors.New("each request requires a URL string and a prompt of at least two characters")
		}
	}
	// The batch inherits caller cancellation and places an outer deadline on the concurrent workers.
	ctx, cancel := context.WithTimeout(parent, 2*webTimeout)
	defer cancel()
	ops := make([]operation, len(input.Requests))
	var workers sync.WaitGroup
	for i, r := range input.Requests {
		// Fetch one independently timed URL and write only its preassigned result slot.
		workers.Go(func() {
			reqCtx, stop := context.WithTimeout(ctx, webTimeout)
			defer stop()
			op := operation{Query: *r.URL}
			content, err := fetchPage(reqCtx, *r.URL, *r.Prompt)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					err = errors.New("Web fetch timed out after 30000ms")
				}
				op.Error = "Error fetching web content: " + err.Error()
			} else {
				op.Result = content
				op.Success = true
			}
			ops[i] = op
		})
	}
	workers.Wait()
	b, err := json.Marshal(ops)
	return Result{Text: string(b)}, err
}

// webClient follows the Fetch standard's twenty redirects. Never forward provider credentials.
var webClient = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if len(via) > 20 || blockedWebURL(req.URL) {
		return errors.New("fetch failed")
	}
	return nil
}}

// blockedWebURL matches Fetch's bad-port check, including explicit ports on redirects.
func blockedWebURL(u *url.URL) bool {
	if u.User != nil {
		return true
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return false
	}
	switch port {
	case 0, 1, 7, 9, 11, 13, 15, 17, 19, 20, 21, 22, 23, 25, 37, 42, 43, 53, 69, 77, 79, 87, 95, 101, 102, 103, 104, 109, 110, 111, 113, 115, 117, 119, 123, 135, 137, 139, 143, 161, 179, 389, 427, 465, 512, 513, 514, 515, 526, 530, 531, 532, 540, 548, 554, 556, 563, 587, 601, 636, 989, 990, 993, 995, 1719, 1720, 1723, 2049, 3659, 4045, 4190, 5060, 5061, 6000, 6566, 6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080:
		return true
	}
	return port > 65535
}

// fetchPage bounds the decompressed body before decoding UTF-8, as the SDK's stream reader does.
func fetchPage(ctx context.Context, address, prompt string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Scheme == "" {
		return "", fmt.Errorf("Invalid URL: %s", address)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("Invalid protocol: %s:. Only http and https are supported.", u.Scheme)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("Invalid URL: %s", address)
	}
	if blockedWebURL(u) {
		return "", errors.New("fetch failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AgentBot/1.0)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,text/plain;q=0.8,*/*;q=0.7")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := webClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, reason, _ := strings.Cut(resp.Status, " ")
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, reason)
	}
	if resp.StatusCode == 204 || resp.StatusCode == 205 {
		return "", errors.New("Failed to read response body")
	}
	// The extra byte distinguishes a body exactly at the cap from an oversized response.
	b, err := io.ReadAll(io.LimitReader(resp.Body, webByteLimit+1))
	if err != nil {
		return "", err
	}
	if len(b) > webByteLimit {
		return "", fmt.Errorf("Response too large: exceeded %d bytes", webByteLimit)
	}
	decoded, err := unicode.UTF8.NewDecoder().Bytes(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}))
	if err != nil {
		return "", err
	}
	content := string(decoded)
	typ := resp.Header.Get("Content-Type")
	switch {
	case strings.Contains(typ, "text/html") || strings.Contains(typ, "application/xhtml"):
		content = webHTMLText(content)
	case strings.Contains(typ, "application/json"):
		var buf bytes.Buffer
		if json.Indent(&buf, bytes.TrimSpace(decoded), "", "  ") == nil {
			content = buf.String()
		}
	}
	// Apply the text cap after formatting and count UTF-16 units to match the tool's JavaScript contract.
	units := utf16.Encode([]rune(content))
	if len(units) > webOutputLimit {
		content = fmt.Sprintf("%s\n\n[Content truncated: showing first %d of %d characters]", string(utf16.Decode(units[:webOutputLimit])), webOutputLimit, len(units))
	}
	return fmt.Sprintf("URL: %s\nContent-Type: %s\nSize: %d bytes\n\n--- Content ---\n%s\n\n--- Analysis Request ---\nPrompt: %s", address, typ, len(b), content, prompt), nil
}

// Preserve the upstream replacement order, including its final collapse of block newlines to spaces.
var webHTMLRules = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile("(?is)<script[^>]*>.*?</script>"), ""},
	{regexp.MustCompile("(?is)<style[^>]*>.*?</style>"), ""},
	{regexp.MustCompile("(?s)<!--.*?-->"), ""},
	{regexp.MustCompile("(?i)<(p|div|br|hr|h[1-6]|li|tr)[^>]*>"), "\n"},
	{regexp.MustCompile("<[^>]+>"), " "},
}
var webDecimalEntity = regexp.MustCompile(`&#([0-9]+);`)

// webHTMLText decodes the SDK's five named entities and decimal JavaScript character codes.
func webHTMLText(s string) string {
	for _, rule := range webHTMLRules {
		s = rule.pattern.ReplaceAllString(s, rule.replacement)
	}
	for _, pair := range [][2]string{{"&nbsp;", " "}, {"&amp;", "&"}, {"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", "\""}} {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	// Decode adjacent entity surrogate pairs together. Keep the original text
	// when there are no decimal entities, without a separate matching pass.
	if matches := webDecimalEntity.FindAllStringIndex(s, -1); len(matches) != 0 {
		var units []uint16
		last := 0
		for _, pos := range matches {
			units = append(units, utf16.Encode([]rune(s[last:pos[0]]))...)
			n, _ := strconv.ParseFloat(s[pos[0]+2:pos[1]-1], 64)
			// JavaScript's String.fromCharCode converts non-finite numbers to zero
			// and wraps finite values to one 16-bit code unit.
			if math.IsInf(n, 0) {
				n = 0
			}
			units = append(units, uint16(math.Mod(n, 65536)))
			last = pos[1]
		}
		units = append(units, utf16.Encode([]rune(s[last:]))...)
		s = string(utf16.Decode(units))
	}
	return strings.Join(strings.FieldsFunc(s, jsSpace), " ")
}
