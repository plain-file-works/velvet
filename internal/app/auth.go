package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coreos/go-oidc/v3/oidc"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"velvet/internal/tui/i18n"
)

const issuer = "https://auth.openai.com"
const resource = "https://api.openai.com/v1"

// tokens represents a token endpoint response; Expires is a lifetime in seconds.
type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	ID      string `json:"id_token"`
	Scope   string `json:"scope"`
	Expires int    `json:"expires_in"`
}

// account stores installation-local OAuth registration, account binding, model selection and
// absolute token expiry.
type account struct {
	Client, Subject, Host, Model string
	Expiry                       time.Time
	Tokens                       tokens
}

// atomicSave syncs a private temporary file in the destination directory and publishes it by
// rename.
func atomicSave(path string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".save-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(data); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

// randomURL generates a URL-safe random value for the browser authorization exchange.
func randomURL() string { return base64.RawURLEncoding.EncodeToString(randBytes(32)) }

// exchange submits an authorization code or refresh grant to the issuer and checks the resulting
// access token and lifetime.
func exchange(ctx context.Context, p url.Values) (tokens, error) {
	var t tokens
	req, e := http.NewRequestWithContext(ctx, "POST", issuer+"/api/accounts/oauth/token", strings.NewReader(p.Encode()))
	if e != nil {
		return t, e
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, e := httpClient.Do(req)
	if e != nil {
		return t, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var v struct{ Error string }
		_ = json.NewDecoder(res.Body).Decode(&v)
		return t, fmt.Errorf("token exchange: HTTP %d (%s)", res.StatusCode, v.Error)
	}
	e = json.NewDecoder(res.Body).Decode(&t)
	if e == nil && (t.Access == "" || t.Expires <= 0) {
		e = errors.New("invalid token response")
	}
	return t, e
}

// launchBrowser opens the authorization URL with the platform launcher or prints the URL for
// manual use.
func launchBrowser(link string) {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	cmd := exec.Command(opener, link)
	if cmd.Start() == nil {
		fmt.Println("Continue with ChatGPT in your browser.")
		go cmd.Wait()
		return
	}
	fmt.Println("Open this authorization URL on this computer:\n" + link)
}

// login receives the loopback callback, exchanges the PKCE code and binds verified identity and
// scope to the account.
func login(ctx context.Context, a *account, openBrowser func(string)) error {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return e
	}
	defer l.Close()
	redirect := "http://" + l.Addr().String() + "/auth/callback"
	// Bind the callback to this request, the ID token to this login, and the
	// authorization code to the original verifier through PKCE.
	state, nonce, verifier := randomURL(), randomURL(), randomURL()
	hash := sha256.Sum256([]byte(verifier))
	p := url.Values{"resource": {resource}, "response_type": {"code"}, "redirect_uri": {redirect}, "scope": {"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"}, "ext_agent_host_id": {a.Host}, "state": {state}, "nonce": {nonce}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}}
	if a.Client == "" {
		p.Set("client_id", "dynamic_agent_client")
		p.Set("agent_name_hint", "Velvet")
	} else {
		p.Set("client_id", a.Client)

	}
	ch := make(chan url.Values, 1)
	// Accept only a matching browser callback and hand its result to login once.
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/auth/callback" || q.Get("state") != state {
			http.Error(w, "Invalid callback", 400)
			return
		}
		select {
		case ch <- q:
			fmt.Fprintln(w, "Authorization received. Return to Velvet.")
		default:
			http.Error(w, "Already received", 409)
		}
	})}
	go srv.Serve(l)
	defer srv.Close()
	link := issuer + "/api/accounts/authorize?" + p.Encode()
	openBrowser(link)
	var q url.Values
	select {
	case q = <-ch:
	case <-ctx.Done():
		return ctx.Err()
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		return errors.New("authorization declined or incomplete")
	}
	client := q.Get("client_id")
	// Match the issued client against the saved registration on later logins.
	if a.Client != "" {
		if client != "" && client != a.Client {
			return errors.New("client mismatch")
		}
		client = a.Client
	}
	if client == "" || client == "dynamic_agent_client" {
		return errors.New("registration returned no issued client ID")
	}
	t, e := exchange(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {redirect}, "client_id": {client}, "code_verifier": {verifier}, "resource": {resource}})
	if e != nil {
		return e
	}
	provider, e := oidc.NewProvider(oidc.ClientContext(ctx, httpClient), issuer)
	if e != nil {
		return e
	}
	claims, e := provider.Verifier(&oidc.Config{ClientID: client}).Verify(ctx, t.ID)
	if e != nil {
		return e
	}
	if claims.Nonce != nonce || claims.Subject == "" || (a.Subject != "" && claims.Subject != a.Subject) {
		return errors.New("identity mismatch")
	}
	if !slices.Contains(strings.Fields(t.Scope), "chatgpt.tokens.use.direct") {
		return errors.New("ChatGPT plan inference permission was not granted")
	}
	a.Client = client
	a.Subject = claims.Subject
	a.Tokens = t
	a.Expiry = time.Now().Add(time.Duration(t.Expires) * time.Second)
	return nil
}

// oauth serializes credential rotation across processes and returns the selected model and access
// token. Interactive callers may register, sign in and select a model.
func oauth(dir string, force, interactive bool) (string, string, error) {
	return oauthAccount(dir, force, interactive, false, "")
}

// oauthAccount can reopen model selection without forcing a new login.
func oauthAccount(dir string, force, interactive, selectModel bool, lang i18n.Language) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	path := filepath.Join(dir, "oauth.json")
	var a account
	lock, e := os.OpenFile(filepath.Join(dir, "auth.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return "", "", e
	}
	defer lock.Close()
	// Refresh can rotate the token. Serialize the read, exchange and save across processes.
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); e != nil {
		return "", "", e
	}
	b, e := os.ReadFile(path)
	if e == nil {
		if e = json.Unmarshal(b, &a); e != nil {
			return "", "", e
		}
	} else if !os.IsNotExist(e) {
		return "", "", e
	}
	if a.Host == "" {
		u := randBytes(16)
		// Set the UUID v4 version bits and the RFC 4122 variant, preserving
		// the other random bits in both bytes.
		u[6] = (u[6] & 15) | 64
		u[8] = (u[8] & 63) | 128
		a.Host = fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
		if e = atomicSave(path, raw(a)); e != nil {
			return "", "", e
		}
	}
	// Refresh slightly before expiration so the next call has time to start.
	// A forced login requires a fresh browser authorization.
	if !force && a.Expiry.Before(time.Now().Add(time.Minute)) && a.Tokens.Refresh != "" {
		t, err := exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Tokens.Refresh}, "client_id": {a.Client}, "resource": {resource}})
		if err != nil {
			return "", "", fmt.Errorf("%w; run velvet login to authorize again", err)
		}
		// A refresh response can omit reusable fields from the prior grant.
		if t.Refresh == "" {
			t.Refresh = a.Tokens.Refresh
		}
		if t.ID == "" {
			t.ID = a.Tokens.ID
		}
		if t.Scope == "" {
			t.Scope = a.Tokens.Scope
		}
		if !slices.Contains(strings.Fields(t.Scope), "chatgpt.tokens.use.direct") {
			return "", "", errors.New("plan permission missing")
		}
		a.Tokens = t
		a.Expiry = time.Now().Add(time.Duration(t.Expires) * time.Second)
		if e = atomicSave(path, raw(a)); e != nil {
			return "", "", e
		}
	}
	if force || a.Tokens.Access == "" || a.Expiry.Before(time.Now()) {
		// Background tool continuations return a login instruction instead of
		// opening a browser while a chat is running.
		if !interactive {
			return "", "", errors.New("authorization expired; run velvet login")
		}
		if e = login(ctx, &a, launchBrowser); e != nil {
			return "", "", e
		}
		if e = atomicSave(path, raw(a)); e != nil {
			return "", "", e
		}
	}
	if a.Model == "" || force || selectModel {
		if !interactive && !selectModel {
			return "", "", errors.New("select a model with velvet login")
		}
		selected, e := pickModel(ctx, connection{resource, a.Tokens.Access, a.Model}, "chatgpt", "", lang)
		if e != nil {
			return "", "", e
		}
		a.Model = selected
		if e = atomicSave(path, raw(a)); e != nil {
			return "", "", e
		}
	}
	return a.Tokens.Access, a.Model, nil
}

// randBytes fills a buffer from the system randomness source. Callers require fresh bytes and
// cannot proceed if that source fails.
func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
