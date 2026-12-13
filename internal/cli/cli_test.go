package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/actindo/actindo-cli/internal/auth"
	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/httpx"
)

// recorded is one request the fake instance received.
type recorded struct {
	Method string
	Path   string // escaped
	Query  url.Values
	Header http.Header
	Body   string
}

// fake is a coreAI instance: OpenAPI views, a small API and an OAuth server.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	requests   []recorded
	busyLeft   int // 429s before /busy succeeds
	viewHits   int
	authParams url.Values
	codes      map[string]string // code → code_challenge
	refresh    string            // the current refresh token
	access     string            // the current access token
	refreshes  int

	// legacy plays an instance without /docs/modules, the login report and
	// token revocation.
	legacy       bool
	viewETag     string     // the widgets view's ETag
	listHits     int        // requests for /docs/modules
	revocations  url.Values // the last revocation request
	revokeStatus int        // the revocation endpoint's answer; 0 means 200
	loginEnded   bool       // the login report answers 401
	loginBody    string     // the login report's answer, if set
}

const totalItems = 230

func newFake(t *testing.T) *fake {
	t.Helper()
	view, err := os.ReadFile("testdata/widgets.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t, codes: map[string]string{}, access: "access-1", refresh: "refresh-1", viewETag: `"w1"`}
	mux := http.NewServeMux()
	mux.HandleFunc("/docs/modules", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listHits++
		if f.legacy {
			http.NotFound(w, r)
			return
		}
		etag := `"l-` + strings.Trim(f.viewETag, `"`) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"modules": []map[string]any{{
			"key": "widgets", "label": "Widgets", "description": "Widgets for tests. They come and go.",
			"url": "/docs/modules/widgets/json?examples=false", "etag": f.viewETag,
		}}})
	})
	mux.HandleFunc("/docs/swagger-config", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"urls":[{"url":"/docs/json","name":"All modules"},{"url":"/docs/modules/widgets/json","name":"Widgets"}]}`))
	})
	mux.HandleFunc("/docs/modules/widgets/json", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.viewHits++
		f.mu.Unlock()
		f.mu.Lock()
		etag := f.viewETag
		f.mu.Unlock()
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(view)
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		m := map[string]any{
			"issuer":                           f.srv.URL,
			"authorization_endpoint":           f.srv.URL + "/api/oauth/auth",
			"token_endpoint":                   f.srv.URL + "/api/oauth/token",
			"code_challenge_methods_supported": []string{"S256"},
			"authorization_response_iss_parameter_supported": true,
		}
		f.mu.Lock()
		if !f.legacy {
			m["revocation_endpoint"] = f.srv.URL + "/api/oauth/revocation"
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/api/oauth/revocation", f.revoke)
	mux.HandleFunc("/api/oauth/auth", f.authorize)
	mux.HandleFunc("/api/oauth/token", f.token)
	mux.HandleFunc("/api/v1/", f.api)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.authParams = q
	code := fmt.Sprintf("code-%d", len(f.codes)+1)
	f.codes[code] = q.Get("code_challenge")
	f.mu.Unlock()
	if q.Get("client_id") != auth.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	target, _ := url.Parse(q.Get("redirect_uri"))
	rq := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {f.srv.URL}}
	target.RawQuery = rq.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (f *fake) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	fail := func(e string) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":%q}`, e)
	}
	if r.Form.Get("client_id") != auth.ClientID {
		fail("invalid_client")
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		challenge, ok := f.codes[r.Form.Get("code")]
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			fail("invalid_grant")
			return
		}
		delete(f.codes, r.Form.Get("code"))
	case "refresh_token":
		if r.Form.Get("refresh_token") != f.refresh {
			fail("invalid_grant")
			return
		}
		f.refreshes++
		f.access = fmt.Sprintf("access-%d", f.refreshes+1)
		f.refresh = fmt.Sprintf("refresh-%d", f.refreshes+1)
	default:
		fail("unsupported_grant_type")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": f.access, "token_type": "Bearer", "expires_in": 3600, "refresh_token": f.refresh, "scope": "api",
	})
}

// revoke ends the login behind a token, as RFC 7009 and coreAI do.
func (f *fake) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revocations = r.PostForm
	if f.revokeStatus != 0 {
		problem(w, f.revokeStatus, "CORE.UNAVAILABLE")
		return
	}
	if r.Method != http.MethodPost || r.PostForm.Get("client_id") != auth.ClientID || r.Header.Get("Authorization") != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"unauthorized_client"}`))
		return
	}
	if t := r.PostForm.Get("token"); t == f.refresh || t == f.access {
		f.refresh, f.access = "revoked", "revoked"
	}
	w.WriteHeader(http.StatusOK)
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"type":"about:blank","title":"x","status":%d,"code":%q,"detail":"detail of %s"}`, status, code, code)
}

func (f *fake) api(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Header: r.Header.Clone(), Body: string(body)})
	access := f.access
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+access {
		problem(w, http.StatusUnauthorized, "CORE.AUTH.EXPIRED_TOKEN")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	path := r.URL.EscapedPath()
	f.mu.Lock()
	legacy, ended, loginBody := f.legacy, f.loginEnded, f.loginBody
	f.mu.Unlock()
	switch {
	case path == "/api/v1/identity/login" && legacy:
		problem(w, http.StatusNotFound, "CORE.ROUTE.NOT_FOUND")
	case path == "/api/v1/identity/login" && ended:
		problem(w, http.StatusUnauthorized, "CORE.AUTH.EXPIRED_TOKEN")
	case path == "/api/v1/identity/login" && loginBody != "":
		_, _ = w.Write([]byte(loginBody))
	case path == "/api/v1/identity/login":
		_, _ = w.Write([]byte(`{"user":{"identityId":"native:u1","username":"casey@example.com","displayName":"Casey Lee"},
		  "tenant":{"host":"shop.example.com"},"client":{"id":"actindo-cli","kind":"cli"},"loginId":"login-1",
		  "restriction":{"readOnly":true,"scopes":["widgets.items.read"]},
		  "authorizedAt":"2026-12-13T09:00:00.000Z","tokenExpiresAt":"2026-12-13T10:00:00.000Z","loginExpiresAt":"2027-03-13T09:00:00.000Z"}`))
	case path == "/api/v1/widgets/busy":
		f.mu.Lock()
		left := f.busyLeft
		if left > 0 {
			f.busyLeft--
		}
		f.mu.Unlock()
		if left > 0 {
			w.Header().Set("Retry-After", "1")
			problem(w, http.StatusTooManyRequests, "CORE.RATE_LIMIT.EXCEEDED")
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	case path == "/api/v1/widgets/items" && r.Method == http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit == 0 {
			limit = 20
		}
		writePage(w, offset, limit)
	case path == "/api/v1/widgets/items/search" && r.Method == "QUERY":
		var q struct{ Limit, Offset int }
		_ = json.Unmarshal(body, &q)
		if q.Limit == 0 {
			q.Limit = 20
		}
		writePage(w, q.Offset, q.Limit)
	case strings.HasSuffix(path, "/missing"):
		problem(w, http.StatusNotFound, "WIDGETS.ITEM.NOT_FOUND")
	case strings.HasSuffix(path, "/locked"):
		problem(w, http.StatusConflict, "WIDGETS.ITEM.LOCKED")
	case strings.HasSuffix(path, "/invalid"):
		problem(w, http.StatusUnprocessableEntity, "WIDGETS.ITEM.INVALID")
	case strings.HasSuffix(path, "/broken"):
		problem(w, http.StatusInternalServerError, "CORE.INTERNAL")
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"key": "W-1", "name": "Widget", "method": r.Method})
	}
}

func writePage(w http.ResponseWriter, offset, limit int) {
	var data []map[string]any
	for i := offset; i < offset+limit && i < totalItems; i++ {
		data = append(data, map[string]any{"key": fmt.Sprintf("W-%d", i), "name": fmt.Sprintf("Widget %d", i), "secret": "x"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data":       data,
		"pagination": map[string]any{"hasMore": offset+limit < totalItems, "limit": limit, "offset": offset},
	})
}

func (f *fake) last() recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		f.t.Fatal("no request recorded")
	}
	return f.requests[len(f.requests)-1]
}

func (f *fake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// memStore is an in-memory token store.
type memStore struct {
	mu sync.Mutex
	m  map[string]*auth.Tokens
}

func (s *memStore) Get(p string) (*auth.Tokens, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[p]
	if !ok {
		return nil, auth.ErrNoTokens
	}
	c := *t
	return &c, nil
}

func (s *memStore) Set(p string, t *auth.Tokens) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *t
	s.m[p] = &c
	return nil
}

func (s *memStore) Delete(p string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, p)
	return nil
}

type env struct {
	t     *testing.T
	fake  *fake
	store auth.Store
	tty   bool
}

// newEnv returns a signed-in environment against a fake instance.
func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ACTINDO_CONFIG_DIR", filepath.Join(dir, "config"))
	t.Setenv("ACTINDO_CACHE_DIR", filepath.Join(dir, "cache"))
	t.Setenv("ACTINDO_PROFILE", "")
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex"))
	httpx.Sleep = func(context.Context, time.Duration) error { return nil }
	f := newFake(t)
	e := &env{t: t, fake: f, store: &memStore{m: map[string]*auth.Tokens{}}}
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("[profiles.default]\nhost = %q\nread_only = true\nscopes = [\"widgets.items.read\"]\n", f.srv.URL)
	if err := os.WriteFile(filepath.Join(dir, "config", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = e.store.Set("default", &auth.Tokens{AccessToken: "access-1", RefreshToken: "refresh-1", ExpiresAt: time.Now().Add(time.Hour)})
	return e
}

type result struct {
	out, err string
	code     int
}

func (e *env) run(stdin string, args ...string) result {
	e.t.Helper()
	var out, errb bytes.Buffer
	a := &App{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb,
		StdinTTY: e.tty, StdoutTTY: e.tty, HTTP: http.DefaultClient, Store: e.store,
		OpenBrowser: func(u string) error { return followToCallback(u) },
	}
	code := a.Run(context.Background(), args)
	return result{out.String(), errb.String(), code}
}

// followToCallback plays the browser: it requests the authorize URL and
// follows the redirect to the CLI's loopback callback.
func followToCallback(u string) error {
	go func() {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get(u)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
		if loc := resp.Header.Get("Location"); loc != "" {
			if r, err := http.Get(loc); err == nil {
				_ = r.Body.Close()
			}
		}
	}()
	return nil
}

func mustCode(t *testing.T, r result, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, code, r.out, r.err)
	}
}

func problemCode(t *testing.T, stderr string) string {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	line := strings.TrimSpace(stderr)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	if err := json.Unmarshal([]byte(line), &p); err != nil {
		t.Fatalf("stderr is not problem+json: %q", stderr)
	}
	return p.Code
}

func TestVerbsMapToMethodsAndPaths(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		args         []string
		method, path string
		body         string
	}{
		{[]string{"widgets", "items", "get", "W 1/x"}, "GET", "/api/v1/widgets/items/W%201%2Fx", ""},
		{[]string{"widgets", "items", "list"}, "GET", "/api/v1/widgets/items", ""},
		{[]string{"widgets", "items", "put", "W-1", "--data", `{"key":"W-1","name":"n"}`}, "PUT", "/api/v1/widgets/items/W-1", `{"key":"W-1","name":"n"}`},
		{[]string{"widgets", "items", "update", "W-1", "-d", `{"name":"n"}`}, "PATCH", "/api/v1/widgets/items/W-1", `{"name":"n"}`},
		{[]string{"widgets", "items", "delete", "W-1", "--yes"}, "DELETE", "/api/v1/widgets/items/W-1", ""},
		{[]string{"widgets", "items", "search", "-d", `{"filter":{}}`}, "QUERY", "/api/v1/widgets/items/search", `{"filter":{}}`},
		{[]string{"widgets", "items", "search"}, "QUERY", "/api/v1/widgets/items/search", `{}`},
		{[]string{"widgets", "items", "archive", "W-1"}, "POST", "/api/v1/widgets/items/W-1/archive", ""},
		{[]string{"widgets", "items", "create", "-d", `{"key":"W-2","name":"n"}`}, "POST", "/api/v1/widgets/items", `{"key":"W-2","name":"n"}`},
		{[]string{"api", "GET", "/api/v1/widgets/items/W-1"}, "GET", "/api/v1/widgets/items/W-1", ""},
		{[]string{"api", "query", "widgets/items/search"}, "QUERY", "/api/v1/widgets/items/search", `{}`},
		{[]string{"api", "PUT", "widgets/items/W-1", "-d", `{"a":1}`}, "PUT", "/api/v1/widgets/items/W-1", `{"a":1}`},
	}
	for _, tc := range cases {
		r := e.run("", tc.args...)
		mustCode(t, r, 0)
		got := e.fake.last()
		if got.Method != tc.method || got.Path != tc.path || got.Body != tc.body {
			t.Errorf("%v: sent %s %s %q, want %s %s %q", tc.args, got.Method, got.Path, got.Body, tc.method, tc.path, tc.body)
		}
		if tc.body != "" && got.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%v: content type %q", tc.args, got.Header.Get("Content-Type"))
		}
	}
}

func TestQueryFlags(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "widgets", "items", "list", "--limit", "5", "--include-count", "--tag", "a", "--tag", "b", "--status", "active", "--param-fields", "x")
	mustCode(t, r, 0)
	q := e.fake.last().Query
	if q.Get("limit") != "5" || q.Get("includeCount") != "true" || strings.Join(q["tag"], ",") != "a,b" ||
		q.Get("status") != "active" || q.Get("fields") != "x" {
		t.Fatalf("query %v", q)
	}
	r = e.run("", "widgets", "items", "list", "--include-count=false")
	mustCode(t, r, 0)
	if e.fake.last().Query.Get("includeCount") != "false" {
		t.Fatalf("query %v", e.fake.last().Query)
	}
}

func TestBodyFromFileAndStdin(t *testing.T) {
	e := newEnv(t)
	file := filepath.Join(t.TempDir(), "item.json")
	_ = os.WriteFile(file, []byte(`{"from":"file"}`), 0o600)
	mustCode(t, e.run("", "widgets", "items", "put", "W-1", "--data", "@"+file), 0)
	if e.fake.last().Body != `{"from":"file"}` {
		t.Fatalf("body %q", e.fake.last().Body)
	}
	mustCode(t, e.run(`{"from":"stdin"}`, "widgets", "items", "put", "W-1", "--data", "-"), 0)
	if e.fake.last().Body != `{"from":"stdin"}` {
		t.Fatalf("body %q", e.fake.last().Body)
	}
	before := e.fake.count()
	r := e.run("", "widgets", "items", "put", "W-1")
	mustCode(t, r, errs.ExitUsage)
	r = e.run("", "widgets", "items", "put", "W-1", "-d", "{nope")
	mustCode(t, r, errs.ExitUsage)
	if e.fake.count() != before {
		t.Fatal("an invalid call reached the server")
	}
}

func TestOutputFlags(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "widgets", "items", "list", "--limit", "2", "--fields", "key")
	mustCode(t, r, 0)
	if !strings.Contains(r.out, `"data":[{"key":"W-0"},{"key":"W-1"}]`) {
		t.Fatalf("fields: %s", r.out)
	}
	r = e.run("", "widgets", "items", "list", "--limit", "3", "--jq", ".data[].key")
	mustCode(t, r, 0)
	if r.out != "W-0\nW-1\nW-2\n" {
		t.Fatalf("jq: %q", r.out)
	}
	r = e.run("", "widgets", "items", "get", "W-1", "--json")
	mustCode(t, r, 0)
	if strings.TrimSpace(r.out) != `{"key":"W-1","method":"GET","name":"Widget"}` {
		t.Fatalf("json: %q", r.out)
	}
	r = e.run("", "widgets", "items", "list", "--jq", ".[")
	mustCode(t, r, errs.ExitUsage)
}

func TestAllStreamsNDJSON(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "widgets", "items", "list", "--all", "--fields", "key")
	mustCode(t, r, 0)
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	if len(lines) != totalItems || lines[0] != `{"key":"W-0"}` || lines[totalItems-1] != fmt.Sprintf(`{"key":"W-%d"}`, totalItems-1) {
		t.Fatalf("%d lines, first %q", len(lines), lines[0])
	}
	if q := e.fake.last().Query; q.Get("limit") != "100" || q.Get("offset") != "200" {
		t.Fatalf("last page query %v", q)
	}
	r = e.run("", "widgets", "items", "search", "--all", "-d", `{"filter":{"a":1}}`, "--jq", ".key")
	mustCode(t, r, 0)
	if n := len(strings.Split(strings.TrimSpace(r.out), "\n")); n != totalItems {
		t.Fatalf("search --all: %d lines", n)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(e.fake.last().Body), &body)
	if body["limit"] != float64(100) || body["offset"] != float64(200) || body["filter"] == nil {
		t.Fatalf("last search body %v", body)
	}
}

func TestProblemsAndExitCodes(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		args []string
		exit int
		code string
	}{
		{[]string{"widgets", "items", "get", "missing"}, errs.ExitNotFound, "WIDGETS.ITEM.NOT_FOUND"},
		{[]string{"widgets", "items", "get", "locked"}, errs.ExitConflict, "WIDGETS.ITEM.LOCKED"},
		{[]string{"widgets", "items", "get", "invalid"}, errs.ExitValidation, "WIDGETS.ITEM.INVALID"},
		{[]string{"widgets", "items", "get", "broken"}, errs.ExitServer, "CORE.INTERNAL"},
		{[]string{"widgets", "items", "nope"}, errs.ExitUsage, "CLI.USAGE"},
		{[]string{"widgets", "items", "get"}, errs.ExitUsage, "CLI.USAGE"},
		{[]string{"widgets", "items", "list", "--bogus"}, errs.ExitUsage, "CLI.USAGE"},
		{[]string{"nosuchmodule"}, errs.ExitUsage, "CLI.USAGE"},
	}
	for _, tc := range cases {
		r := e.run("", tc.args...)
		if r.code != tc.exit {
			t.Errorf("%v: exit %d, want %d (%s)", tc.args, r.code, tc.exit, r.err)
			continue
		}
		if got := problemCode(t, r.err); got != tc.code {
			t.Errorf("%v: code %q, want %q", tc.args, got, tc.code)
		}
		if r.out != "" {
			t.Errorf("%v: stdout %q on error", tc.args, r.out)
		}
	}
}

func TestDeleteNeedsYesWithoutTTY(t *testing.T) {
	e := newEnv(t)
	before := e.fake.count()
	r := e.run("", "widgets", "items", "delete", "W-1")
	mustCode(t, r, errs.ExitUsage)
	if problemCode(t, r.err) != "CLI.CONFIRMATION_REQUIRED" || e.fake.count() != before {
		t.Fatalf("%s", r.err)
	}
	r = e.run("", "api", "DELETE", "widgets/items/W-1")
	mustCode(t, r, errs.ExitUsage)

	e.tty = true // with a terminal the user is asked
	r = e.run("n\n", "widgets", "items", "delete", "W-1")
	mustCode(t, r, errs.ExitUsage)
	r = e.run("y\n", "widgets", "items", "delete", "W-1")
	mustCode(t, r, 0)
	if e.fake.last().Method != "DELETE" {
		t.Fatal("delete not sent")
	}
}

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestIdempotencyKey(t *testing.T) {
	e := newEnv(t)
	mustCode(t, e.run("", "widgets", "items", "archive", "W-1"), 0)
	k1 := e.fake.last().Header.Get("Idempotency-Key")
	mustCode(t, e.run("", "widgets", "items", "archive", "W-1"), 0)
	k2 := e.fake.last().Header.Get("Idempotency-Key")
	if !uuidV4.MatchString(k1) || k1 == k2 {
		t.Fatalf("keys %q %q", k1, k2)
	}
	mustCode(t, e.run("", "widgets", "items", "archive", "W-1", "--idempotency-key", "11111111-1111-4111-8111-111111111111"), 0)
	if e.fake.last().Header.Get("Idempotency-Key") != "11111111-1111-4111-8111-111111111111" {
		t.Fatal("override ignored")
	}
	mustCode(t, e.run("", "widgets", "items", "put", "W-1", "-d", "{}"), 0)
	if e.fake.last().Header.Get("Idempotency-Key") != "" {
		t.Fatal("PUT got an idempotency key")
	}
}

func TestRateLimitRetry(t *testing.T) {
	e := newEnv(t)
	var waits []time.Duration
	httpx.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	e.fake.busyLeft = 2
	r := e.run("", "api", "GET", "widgets/busy")
	mustCode(t, r, 0)
	if len(waits) != 2 || waits[0] != time.Second {
		t.Fatalf("waits %v", waits)
	}
	e.fake.busyLeft = 100
	r = e.run("", "api", "GET", "widgets/busy")
	mustCode(t, r, errs.ExitRateLimited)
	if problemCode(t, r.err) != "CORE.RATE_LIMIT.EXCEEDED" {
		t.Fatal(r.err)
	}
	if len(waits) != 2+httpx.MaxRetries {
		t.Fatalf("retries not bounded: %d waits", len(waits))
	}
}

func TestTransparentRefresh(t *testing.T) {
	e := newEnv(t)
	// An expired access token is refreshed before the call.
	_ = e.store.Set("default", &auth.Tokens{AccessToken: "access-1", RefreshToken: "refresh-1", ExpiresAt: time.Now().Add(-time.Minute)})
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.last().Header.Get("Authorization") != "Bearer access-2" {
		t.Fatalf("auth %q", e.fake.last().Header.Get("Authorization"))
	}
	stored, _ := e.store.Get("default")
	if stored.RefreshToken != "refresh-2" {
		t.Fatalf("rotated refresh token not stored: %+v", stored)
	}
	// A token the server refuses is refreshed once and the call retried.
	e.fake.mu.Lock()
	e.fake.access = "rotated-elsewhere"
	e.fake.mu.Unlock()
	_ = e.store.Set("default", &auth.Tokens{AccessToken: "access-2", RefreshToken: "refresh-2", ExpiresAt: time.Now().Add(time.Hour)})
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.refreshes != 2 {
		t.Fatalf("refreshes %d", e.fake.refreshes)
	}
	// A refresh token that no longer works ends the login.
	_ = e.store.Set("default", &auth.Tokens{AccessToken: "old", RefreshToken: "replayed", ExpiresAt: time.Now().Add(-time.Minute)})
	r := e.run("", "widgets", "items", "get", "W-1")
	mustCode(t, r, errs.ExitAuth)
	if problemCode(t, r.err) != "CLI.AUTH.LOGIN_EXPIRED" {
		t.Fatal(r.err)
	}
	if _, err := e.store.Get("default"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("dead tokens kept")
	}
}

func TestNotSignedIn(t *testing.T) {
	e := newEnv(t)
	_ = e.store.Delete("default")
	r := e.run("", "widgets", "items", "get", "W-1")
	mustCode(t, r, errs.ExitAuth)
	if problemCode(t, r.err) != "CLI.AUTH.NOT_SIGNED_IN" {
		t.Fatal(r.err)
	}
}

// ageCache makes every cached document stale, as if a minute had passed.
func ageCache(t *testing.T) {
	t.Helper()
	err := filepath.Walk(filepath.Join(os.Getenv("ACTINDO_CACHE_DIR"), "specs"), func(p string, _ os.FileInfo, _ error) error {
		if !strings.HasSuffix(p, ".meta") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["checkedAt"] = "2000-01-01T00:00:00Z"
		raw, _ = json.Marshal(m)
		return os.WriteFile(p, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCommandTreeIsCachedAndRevalidated(t *testing.T) {
	e := newEnv(t)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.viewHits != 1 || e.fake.listHits != 1 {
		t.Fatalf("view fetched %d, list %d times within the cache's max age", e.fake.viewHits, e.fake.listHits)
	}
	// Stale: the module list is revalidated (304), and its view ETag shows
	// the cached view is current, so the view needs no request.
	ageCache(t)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.viewHits != 1 || e.fake.listHits != 2 {
		t.Fatalf("view hits %d, list hits %d", e.fake.viewHits, e.fake.listHits)
	}
	// A changed view is fetched again.
	e.fake.mu.Lock()
	e.fake.viewETag = `"w2"`
	e.fake.mu.Unlock()
	ageCache(t)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.viewHits != 2 {
		t.Fatalf("view hits %d after the view changed", e.fake.viewHits)
	}
}

func TestCommandTreeOnLegacyInstance(t *testing.T) {
	e := newEnv(t)
	e.fake.legacy = true
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.listHits != 1 {
		t.Fatalf("/docs/modules asked %d times; its absence is not cached", e.fake.listHits)
	}
	// Stale: the view is revalidated with its own ETag.
	ageCache(t)
	mustCode(t, e.run("", "widgets", "items", "get", "W-1"), 0)
	if e.fake.viewHits != 2 {
		t.Fatalf("view hits %d", e.fake.viewHits)
	}
	r := e.run("", "--help")
	mustCode(t, r, 0)
	if !strings.Contains(r.out, "Widgets") || strings.Contains(r.out, "Widgets for tests") {
		t.Fatalf("root help:\n%s", r.out)
	}
}

func TestHelpFromSpec(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "widgets", "items", "list", "--help")
	mustCode(t, r, 0)
	for _, want := range []string{"List items", "Required scope: `widgets.items.read`", "Request: GET /api/v1/widgets/items",
		"--include-count", "--param-fields", "--all", "(one of: active, archived)"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("help lacks %q:\n%s", want, r.out)
		}
	}
	r = e.run("", "widgets", "items", "list", "--help")
	if !strings.Contains(r.out, "Scopes: widgets.items.read") {
		t.Errorf("help lacks the scopes:\n%s", r.out)
	}
	r = e.run("", "widgets", "items", "archive", "--help")
	if !strings.Contains(r.out, "One of the scopes: widgets.items.archive, widgets.items.write") {
		t.Errorf("help lacks the scope choice:\n%s", r.out)
	}
	r = e.run("", "--help")
	mustCode(t, r, 0)
	if !strings.Contains(r.out, "widgets") || !strings.Contains(r.out, "Widgets — Widgets for tests.") ||
		strings.Contains(r.out, "come and go") {
		t.Errorf("root help lacks the module and its first sentence:\n%s", r.out)
	}
	r = e.run("", "widgets", "--help")
	mustCode(t, r, 0)
	if !strings.Contains(r.out, "Widgets for tests. They come and go.") {
		t.Errorf("module help lacks the description:\n%s", r.out)
	}
}

func TestFixedCommandName(t *testing.T) {
	e := newEnv(t)
	mustCode(t, e.run("", "widgets", "items", "history", "W-1"), 0)
	if got := e.fake.last(); got.Method != "GET" || got.Path != "/api/v1/widgets/items/W-1/revisions" {
		t.Fatalf("sent %s %s", got.Method, got.Path)
	}
	mustCode(t, e.run("", "widgets", "items", "revisions", "list", "W-1"), errs.ExitUsage)
}

func TestScopesCommand(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "scopes", "widgets", "items", "list")
	mustCode(t, r, 0)
	if r.out != "widgets.items.read\n" || !strings.Contains(r.err, "--read-only") {
		t.Fatalf("%q %q", r.out, r.err)
	}
	// A choice of scopes takes the first unless another command needs one.
	r = e.run("", "scopes", "widgets", "items", "list", "widgets", "items", "archive")
	mustCode(t, r, 0)
	if r.out != "widgets.items.archive,widgets.items.read\n" || strings.Contains(r.err, "--read-only") {
		t.Fatalf("%q %q", r.out, r.err)
	}
	r = e.run("", "scopes", "widgets", "items", "archive", "widgets", "items", "put", "widgets", "items", "history")
	mustCode(t, r, 0)
	if r.out != "widgets.items.read,widgets.items.write\n" {
		t.Fatalf("%q", r.out)
	}
	r = e.run("", "scopes", "widgets", "items", "list", "widgets", "busy", "list", "--json")
	mustCode(t, r, 0)
	var res scopesResult
	if err := json.Unmarshal([]byte(r.out), &res); err != nil {
		t.Fatal(err)
	}
	if !res.ReadOnly || len(res.Commands) != 2 || res.Commands[1].Command != "actindo widgets busy list" ||
		len(res.Commands[1].Scopes) != 0 || !strings.Contains(r.err, "no fixed scope") {
		t.Fatalf("%s %s", r.out, r.err)
	}
	mustCode(t, e.run("", "scopes", "widgets", "items", "nope"), errs.ExitUsage)
	mustCode(t, e.run("", "scopes", "nosuchmodule", "list"), errs.ExitUsage)
	mustCode(t, e.run("", "scopes", "widgets"), errs.ExitUsage)
}

func TestDescribe(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "widgets", "items", "put", "--describe")
	mustCode(t, r, 0)
	var d struct {
		Method    string
		Path      string
		Scopes    []string
		Arguments []struct{ Name string }
		Body      struct {
			Required bool
			Schema   struct {
				Required   []string
				Properties map[string]any
			}
			Example map[string]any
		}
	}
	if err := json.Unmarshal([]byte(r.out), &d); err != nil {
		t.Fatalf("%v: %s", err, r.out)
	}
	if d.Method != "PUT" || d.Arguments[0].Name != "key" || !d.Body.Required || d.Body.Example["key"] != "W-1" ||
		len(d.Scopes) != 1 || d.Scopes[0] != "widgets.items.write" ||
		len(d.Body.Schema.Required) != 2 || d.Body.Schema.Properties["parent"] == nil {
		t.Fatalf("%+v", d)
	}
}

func TestDryRun(t *testing.T) {
	e := newEnv(t)
	before := e.fake.count()
	r := e.run("", "widgets", "items", "put", "W-1", "-d", `{"a":1}`, "--dry-run")
	mustCode(t, r, 0)
	if e.fake.count() != before || !strings.Contains(r.out, `"method":"PUT"`) || !strings.Contains(r.out, `"body":{"a":1}`) {
		t.Fatalf("%s", r.out)
	}
}

func TestLoginWithBrowser(t *testing.T) {
	e := newEnv(t)
	keyring.MockInit()
	e.store = auth.KeyringStore{} // the OS keychain (mocked)
	r := e.run("", "--profile", "shop", "login", e.fake.srv.URL, "--read-only", "--scopes", "widgets.items.read,orders.orders.read")
	mustCode(t, r, 0)
	p := e.fake.authParams
	if p.Get("read_only") != "true" || p.Get("scope") != "widgets.items.read orders.orders.read" ||
		!strings.HasPrefix(p.Get("redirect_uri"), "http://127.0.0.1:") || !strings.HasSuffix(p.Get("redirect_uri"), "/callback") ||
		p.Get("state") == "" {
		t.Fatalf("authorize params %v", p)
	}
	tok, err := auth.KeyringStore{}.Get("shop")
	if err != nil || tok.AccessToken != "access-1" || tok.RefreshToken != "refresh-1" {
		t.Fatalf("keychain: %+v %v", tok, err)
	}
	r = e.run("", "--profile", "shop", "auth", "status", "--json")
	mustCode(t, r, 0)
	var s authStatus
	_ = json.Unmarshal([]byte(r.out), &s)
	if !s.SignedIn || s.Host != e.fake.srv.URL || s.Source != "server" || !s.Granted.ReadOnly {
		t.Fatalf("status %s", r.out)
	}
	mustCode(t, e.run("", "--profile", "shop", "logout"), 0)
	if _, err := (auth.KeyringStore{}).Get("shop"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("tokens kept after logout")
	}
	r = e.run("", "--profile", "shop", "auth", "status", "--json")
	mustCode(t, r, errs.ExitAuth)
}

func TestLoginNoBrowser(t *testing.T) {
	e := newEnv(t)
	// The user signs in elsewhere and pastes the code. Play that browser:
	// read the URL the CLI prints, authorize, and paste the code.
	pr, pw := io.Pipe()
	var out, errb safeBuffer
	a := &App{Stdin: pr, Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient, Store: e.store}
	done := make(chan int)
	go func() { done <- a.Run(context.Background(), []string{"login", e.fake.srv.URL, "--no-browser"}) }()
	var authURL string
	for i := 0; i < 200 && authURL == ""; i++ {
		authURL = regexp.MustCompile(`http://\S+/api/oauth/auth\?\S+`).FindString(errb.String())
		time.Sleep(10 * time.Millisecond)
	}
	if authURL == "" {
		t.Fatalf("no URL printed: %s", errb.String())
	}
	u, _ := url.Parse(authURL)
	if u.Query().Get("redirect_uri") != e.fake.srv.URL+auth.PasteCodePath {
		t.Fatalf("redirect_uri %q", u.Query().Get("redirect_uri"))
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	page, _ := url.Parse(resp.Header.Get("Location"))
	_, _ = fmt.Fprintln(pw, page.Query().Get("code"))
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	tok, _ := e.store.Get("default")
	if tok.AccessToken != "access-1" {
		t.Fatalf("tokens %+v", tok)
	}
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestMCPConfig(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "mcp", "config", "https://shop.actindo.com", "--client", "claude")
	mustCode(t, r, 0)
	var doc map[string]map[string]map[string]string
	if err := json.Unmarshal([]byte(r.out), &doc); err != nil {
		t.Fatal(err)
	}
	if s := doc["mcpServers"]["actindo-shop"]; s["type"] != "http" || s["url"] != "https://shop.actindo.com/api/v1/mcp" {
		t.Fatalf("%s", r.out)
	}
	if !strings.Contains(r.err, "/mcp") {
		t.Fatalf("no next step: %s", r.err)
	}
	r = e.run("", "mcp", "config", "shop.actindo.com", "--client", "codex", "--name", "shop")
	mustCode(t, r, 0)
	if r.out != "[mcp_servers.shop]\nurl = \"https://shop.actindo.com/api/v1/mcp\"\n" || !strings.Contains(r.err, "codex mcp login shop") {
		t.Fatalf("%q %q", r.out, r.err)
	}

	codex := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
	_ = os.MkdirAll(filepath.Dir(codex), 0o700)
	_ = os.WriteFile(codex, []byte("# mine\nmodel = \"x\"\n\n[mcp_servers.other]\nurl = \"https://other\"\n"), 0o600)
	mustCode(t, e.run("", "mcp", "config", "https://shop.actindo.com", "--client", "codex", "--write"), 0)
	r = e.run("", "mcp", "config", "https://shop.actindo.com", "--client", "codex", "--write")
	mustCode(t, r, errs.ExitConflict)
	mustCode(t, e.run("", "mcp", "config", "https://shop.actindo.com", "--client", "codex", "--write", "--force"), 0)
	got, _ := os.ReadFile(codex)
	want := "# mine\nmodel = \"x\"\n\n[mcp_servers.other]\nurl = \"https://other\"\n\n[mcp_servers.actindo-shop]\nurl = \"https://shop.actindo.com/api/v1/mcp\"\n"
	if string(got) != want {
		t.Fatalf("config.toml:\n%s", got)
	}
	mustCode(t, e.run("", "mcp", "config", "http://shop.actindo.com", "--client", "claude"), errs.ExitUsage)
}

func TestVersionAndUnknownProfile(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "version")
	mustCode(t, r, 0)
	if !strings.HasPrefix(r.out, "actindo ") {
		t.Fatal(r.out)
	}
	r = e.run("", "--profile", "../x", "auth", "status")
	mustCode(t, r, errs.ExitUsage)
}
