package app

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// transportFunc lets the login test serve issuer endpoints through an in-process HTTP transport.
type transportFunc func(*http.Request) (*http.Response, error)

// RoundTrip dispatches an HTTP request to the test's issuer handler.
func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestOAuthPlanLogin exercises browser login, token verification and account binding with a
// simulated issuer.
func TestOAuthPlanLogin(t *testing.T) {
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	enc := base64.RawURLEncoding.EncodeToString
	var params url.Values
	previous := httpClient
	// Restore the original transport before any subsequent test can use it.
	defer func() { httpClient = previous }()
	// Serve the expected issuer endpoints in-process and reject unrelated requests.
	httpClient = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		var payload any
		switch r.URL.Path {
		case "/api/accounts/oauth/token":
			if e := r.ParseForm(); e != nil {
				return nil, e
			}
			challenge := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if enc(challenge[:]) != params.Get("code_challenge") || r.Form.Get("client_id") != "issued" || r.Form.Get("redirect_uri") != params.Get("redirect_uri") {
				return nil, fmt.Errorf("invalid PKCE exchange")
			}
			h := enc(raw(obj{"alg": "RS256", "kid": "test"})) + "." + enc(raw(obj{"iss": issuer, "aud": "issued", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "sub": "tester", "nonce": params.Get("nonce")}))
			sum := sha256.Sum256([]byte(h))
			sig, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			if e != nil {
				return nil, e
			}
			payload = tokens{Access: "test", Refresh: "refresh", Scope: "chatgpt.tokens.use.direct", Expires: 3600, ID: h + "." + enc(sig)}
		case "/.well-known/openid-configuration":
			payload = obj{"issuer": issuer, "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}}
		case "/jwks":
			payload = obj{"keys": []obj{{"kty": "RSA", "alg": "RS256", "kid": "test", "n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes())}}}
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.Path)
		}
		b, _ := json.Marshal(payload)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
	a := account{Host: "test-host"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Simulate the browser by sending one mismatched callback and then the expected one.
	e = login(ctx, &a, func(link string) {
		u, _ := url.Parse(link)
		params = u.Query()
		if params.Get("client_id") != "dynamic_agent_client" {
			t.Fatal("missing dynamic registration")
		}
		for _, state := range []string{"wrong", params.Get("state")} {
			v := url.Values{"code": {"example"}, "client_id": {"issued"}, "state": {state}}
			r, e := http.Get(params.Get("redirect_uri") + "?" + v.Encode())
			if e != nil {
				t.Fatal(e)
			}
			r.Body.Close()
			if state == "wrong" && r.StatusCode != 400 {
				t.Fatal("callback accepted wrong state")
			}
		}
	})
	if e != nil || a.Subject != "tester" || a.Client != "issued" {
		t.Fatalf("registration failed: %v", e)
	}
}

// TestOAuthRefreshIsSerialized ensures concurrent opens share one token rotation.
func TestOAuthRefreshIsSerialized(t *testing.T) {
	dir := t.TempDir()
	account := account{Host: "fixture-host", Client: "fixture-client", Model: "fixture-model",
		Tokens: tokens{Refresh: "original-refresh", Scope: "chatgpt.tokens.use.direct"}}
	if err := atomicSave(filepath.Join(dir, "oauth.json"), raw(account)); err != nil {
		t.Fatal(err)
	}
	var refreshes atomic.Int32
	previous := httpClient
	defer func() { httpClient = previous }()
	httpClient = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "auth.openai.com" || r.URL.Path != "/api/accounts/oauth/token" {
			return nil, fmt.Errorf("unexpected OAuth endpoint: %s", r.URL)
		}
		refreshes.Add(1)
		// Leave time for the other caller to reach the file lock during the exchange.
		time.Sleep(100 * time.Millisecond)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"fresh-access","refresh_token":"fresh-refresh","expires_in":3600}`))}, nil
	})}
	var calls sync.WaitGroup
	for range 2 {
		calls.Go(func() {
			access, model, err := oauth(dir, false, false)
			if err != nil || access != "fresh-access" || model != "fixture-model" {
				t.Errorf("OAuth did not return the saved refresh result: %q %q %v", access, model, err)
			}
		})
	}
	calls.Wait()
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("expected one token exchange, got %d", got)
	}
}
