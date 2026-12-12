package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWebFetchBatch exercises the model-facing handler and verifies ordered, independent results.
func TestWebFetchBatch(t *testing.T) {
	// Serve redirects, HTML, and JSON while checking that fetch sends only its own request headers.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.UserAgent() != "Mozilla/5.0 (compatible; AgentBot/1.0)" || r.Header.Get("Accept-Language") != "en-US,en;q=0.9" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request headers")
		}
		switch r.URL.Path {
		case "/go":
			http.Redirect(w, r, "/html", 302)
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<P>A</P><script>hidden</script><!--omit--><div>&amp;lt; &#55357;&#56832;</div>")
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"z":0,"a":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	urls := []string{srv.URL + "/go", srv.URL + "/missing", srv.URL + "/json", "file:///example"}
	var requests []map[string]string
	for _, u := range urls {
		requests = append(requests, map[string]string{"url": u, "prompt": "😀"})
	}
	args, _ := json.Marshal(map[string]any{"requests": requests})
	out := Execute(context.Background(), "", "fetch_web_content", string(args))
	var ops []operation
	if err := json.Unmarshal([]byte(out.Text), &ops); err != nil || len(ops) != len(urls) {
		t.Fatal(out.Text)
	}
	for i, op := range ops {
		if op.Query != urls[i] {
			t.Fatal(op)
		}
	}
	if !ops[0].Success || !strings.Contains(ops[0].Result, "URL: "+urls[0]) || !strings.Contains(ops[0].Result, "--- Content ---\nA < 😀\n\n--- Analysis Request ---\nPrompt: 😀") {
		t.Fatal(ops[0])
	}
	if ops[1].Success || !strings.Contains(ops[1].Error, "HTTP 404: Not Found") {
		t.Fatal(ops[1])
	}
	if !ops[2].Success || !strings.Contains(ops[2].Result, "{\n  \"z\": 0,\n  \"a\": 1\n}") {
		t.Fatal(ops[2])
	}
	if ops[3].Success || !strings.Contains(ops[3].Error, "Invalid protocol: file:") {
		t.Fatal(ops[3])
	}
}

// TestWebFetchLimits distinguishes downloaded bytes from output measured in UTF-16 units.
func TestWebFetchLimits(t *testing.T) {
	// Serve fixtures at and beyond the download limit and one with supplementary Unicode characters.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		switch r.URL.Path {
		case "/exact":
			fmt.Fprint(w, strings.Repeat("x", webByteLimit))
		case "/over":
			fmt.Fprint(w, strings.Repeat("x", webByteLimit+1))
		default:
			fmt.Fprint(w, strings.Repeat("😀", 25000)+"!")
		}
	}))
	defer srv.Close()
	for _, tc := range []struct{ path, want string }{{"/exact", "first 50000 of 5000000 characters"}, {"/emoji", "first 50000 of 50001 characters"}, {"/over", "Response too large: exceeded 5000000 bytes"}} {
		out, err := fetchPage(context.Background(), srv.URL+tc.path, "test")
		if err != nil {
			out = err.Error()
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("%s missing %q", tc.path, tc.want)
		}
	}
}
