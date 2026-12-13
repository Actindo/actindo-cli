package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPKCE(t *testing.T) {
	p := NewPKCE()
	sum := sha256.Sum256([]byte(p.Verifier))
	if p.Challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || len(p.Verifier) < 43 {
		t.Fatalf("%+v", p)
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"shop.actindo.com":                  "https://shop.actindo.com",
		"https://Shop.actindo.com/x?y=1":    "https://shop.actindo.com",
		"http://127.0.0.1:8080":             "http://127.0.0.1:8080",
		"http://tenant.localhost:3000/path": "http://tenant.localhost:3000",
	} {
		if got, err := NormalizeOrigin(in); err != nil || got != want {
			t.Errorf("%q → %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://shop.actindo.com", "ftp://x", "https://u:p@x"} {
		if _, err := NormalizeOrigin(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestCheckResponseAndPaste(t *testing.T) {
	ok := url.Values{"code": {"c"}, "state": {"s"}, "iss": {"https://i"}}
	if c, err := checkResponse(ok, "s", "https://i"); err != nil || c != "c" {
		t.Fatalf("%q %v", c, err)
	}
	for _, q := range []url.Values{
		{"code": {"c"}, "state": {"other"}},
		{"code": {"c"}, "state": {"s"}, "iss": {"https://evil"}},
		{"error": {"access_denied"}, "state": {"s"}},
		{"state": {"s"}},
	} {
		if _, err := checkResponse(q, "s", "https://i"); err == nil {
			t.Errorf("%v accepted", q)
		}
	}
	if c, _ := ParsePasted("  abc \n", "s", ""); c != "abc" {
		t.Fatal(c)
	}
	if c, err := ParsePasted("https://i/_ui/oauth/cli-code?code=x&state=s&iss=https%3A%2F%2Fi", "s", "https://i"); err != nil || c != "x" {
		t.Fatalf("%q %v", c, err)
	}
	if _, err := ParsePasted("https://i/_ui/oauth/cli-code?code=x&state=bad", "s", ""); err == nil {
		t.Fatal("foreign state accepted")
	}
}

type mem struct {
	mu sync.Mutex
	t  map[string]Tokens
}

func (m *mem) Get(p string) (*Tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.t[p]
	if !ok {
		return nil, ErrNoTokens
	}
	return &t, nil
}
func (m *mem) Set(p string, t *Tokens) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.t[p] = *t
	return nil
}
func (m *mem) Delete(p string) error { m.mu.Lock(); defer m.mu.Unlock(); delete(m.t, p); return nil }

// Parallel CLI processes must not replay one refresh token: a replay would
// revoke the login. Sessions sharing a store and lock directory refresh once.
func TestConcurrentRefreshUsesTheTokenOnce(t *testing.T) {
	var refreshes atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-authorization-server" {
			_ = json.NewEncoder(w).Encode(Metadata{Issuer: srv.URL, AuthorizationEndpoint: srv.URL + "/a",
				TokenEndpoint: srv.URL + "/t", CodeChallengeMethodsSupported: []string{"S256"}})
			return
		}
		_ = r.ParseForm()
		if r.Form.Get("refresh_token") != "r1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		n := refreshes.Add(1)
		time.Sleep(20 * time.Millisecond)
		_, _ = fmt.Fprintf(w, `{"access_token":"a%d","token_type":"Bearer","expires_in":3600,"refresh_token":"r%d"}`, n+1, n+1)
	}))
	defer srv.Close()
	store := &mem{t: map[string]Tokens{"p": {AccessToken: "a1", RefreshToken: "r1", ExpiresAt: time.Now().Add(-time.Minute)}}}
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := &Session{Profile: "p", Client: &Client{Origin: srv.URL}, Store: store, LockDir: dir}
			tok, err := s.AccessToken(context.Background())
			if err == nil && tok != "a2" {
				err = fmt.Errorf("token %q", tok)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if refreshes.Load() != 1 {
		t.Fatalf("%d refreshes", refreshes.Load())
	}
}

func TestDiscoverRejectsForeignIssuer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(Metadata{Issuer: "https://other", AuthorizationEndpoint: "x", TokenEndpoint: "y",
			CodeChallengeMethodsSupported: []string{"S256"}})
	}))
	defer srv.Close()
	if _, err := (&Client{Origin: srv.URL}).Discover(context.Background()); err == nil {
		t.Fatal("foreign issuer accepted")
	}
}

func TestAuthorizeURL(t *testing.T) {
	m := &Metadata{AuthorizationEndpoint: "https://h/api/oauth/auth"}
	u, _ := url.Parse(AuthorizeURL(m, AuthorizeRequest{RedirectURI: "http://127.0.0.1:1/callback", State: "s",
		PKCE: PKCE{Challenge: "c"}, ReadOnly: true, Scopes: []string{"a.b.read", "c.d.write"}}))
	q := u.Query()
	if q.Get("client_id") != "actindo-cli" || q.Get("scope") != "a.b.read c.d.write" || q.Get("read_only") != "true" ||
		q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		t.Fatalf("%v", q)
	}
}
