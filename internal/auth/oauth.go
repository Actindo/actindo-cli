package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/httpx"
)

// ClientID is the CLI's public OAuth client. It is public by design: the
// client has no secret and every sign-in uses PKCE.
const ClientID = "actindo-cli"

// PasteCodePath is the page that shows the code for --no-browser sign-in.
const PasteCodePath = "/_ui/oauth/cli-code"

// NormalizeOrigin turns "shop.actindo.com" or "https://shop.actindo.com/x"
// into "https://shop.actindo.com". Plain http is allowed only for loopback
// hosts, for local development.
func NormalizeOrigin(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errs.Usage("a host is required, e.g. https://<prefix>.actindo.com")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", errs.Usage("invalid host %q", raw)
	}
	if u.User != nil {
		return "", errs.Usage("invalid host %q: no user info allowed", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !IsLoopbackHost(u.Hostname()) {
			return "", errs.Usage("invalid host %q: use https", raw)
		}
	default:
		return "", errs.Usage("invalid host %q: use https", raw)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// IsLoopbackHost reports whether a host name points at this machine.
func IsLoopbackHost(h string) bool {
	h = strings.ToLower(h)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Metadata is the RFC 8414 authorization server metadata the CLI reads.
type Metadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RevocationEndpoint            string   `json:"revocation_endpoint,omitempty"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	ISSParameterSupported         bool     `json:"authorization_response_iss_parameter_supported"`
}

// Client talks to one instance's authorization server.
type Client struct {
	Origin    string
	HTTP      *http.Client
	UserAgent string
}

// Discover reads /.well-known/oauth-authorization-server.
func (c *Client) Discover(ctx context.Context) (*Metadata, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Origin+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	c.headers(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, errs.New(errs.ExitGeneral, "CLI.NETWORK", "reach %s: %v", c.Origin, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		e := errs.FromResponse(resp.StatusCode, body)
		e.Problem.Detail = fmt.Sprintf("%s offers no sign-in for the CLI (%s). Only native coreAI tenants are supported.",
			c.Origin, strings.TrimSpace(e.Problem.Code+" "+e.Problem.Detail))
		return nil, e
	}
	var m Metadata
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("read authorization server metadata: %w", err)
	}
	if strings.TrimSuffix(m.Issuer, "/") != c.Origin {
		return nil, errs.Auth("CLI.AUTH.ISSUER_MISMATCH", "authorization server issuer %q does not match %s", m.Issuer, c.Origin)
	}
	if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" {
		return nil, errs.Auth("CLI.AUTH.METADATA", "authorization server metadata of %s lacks endpoints", c.Origin)
	}
	s256 := false
	for _, x := range m.CodeChallengeMethodsSupported {
		s256 = s256 || x == "S256"
	}
	if !s256 {
		return nil, errs.Auth("CLI.AUTH.METADATA", "authorization server of %s does not support PKCE S256", c.Origin)
	}
	return &m, nil
}

// PKCE is a code verifier and its S256 challenge.
type PKCE struct {
	Verifier  string
	Challenge string
}

// NewPKCE creates a PKCE pair (RFC 7636).
func NewPKCE() PKCE {
	v := randomString(32)
	sum := sha256.Sum256([]byte(v))
	return PKCE{Verifier: v, Challenge: base64.RawURLEncoding.EncodeToString(sum[:])}
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// AuthorizeRequest describes one sign-in.
type AuthorizeRequest struct {
	RedirectURI string
	State       string
	PKCE        PKCE
	ReadOnly    bool
	Scopes      []string
}

// AuthorizeURL builds the authorization request URL.
func AuthorizeURL(m *Metadata, r AuthorizeRequest) string {
	q := url.Values{}
	q.Set("client_id", ClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", r.RedirectURI)
	q.Set("code_challenge", r.PKCE.Challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", r.State)
	if len(r.Scopes) > 0 {
		q.Set("scope", strings.Join(r.Scopes, " "))
	}
	if r.ReadOnly {
		q.Set("read_only", "true")
	}
	sep := "?"
	if strings.Contains(m.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	return m.AuthorizationEndpoint + sep + q.Encode()
}

// NewState returns a random state value.
func NewState() string { return randomString(16) }

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// Exchange trades an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, m *Metadata, code, verifier, redirectURI string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", ClientID)
	form.Set("code", code)
	form.Set("code_verifier", verifier)
	form.Set("redirect_uri", redirectURI)
	return c.token(ctx, m, form)
}

// Refresh trades a refresh token for new tokens. The refresh token rotates.
func (c *Client) Refresh(ctx context.Context, m *Metadata, refreshToken string) (*Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", ClientID)
	form.Set("refresh_token", refreshToken)
	t, err := c.token(ctx, m, form)
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && e.Problem.Code == "OAUTH.invalid_grant" {
			return nil, errs.Auth("CLI.AUTH.LOGIN_EXPIRED",
				"the login has ended (expired, revoked or replaced); sign in again with: actindo login %s", c.Origin)
		}
		return nil, err
	}
	if t.RefreshToken == "" {
		t.RefreshToken = refreshToken
	}
	return t, nil
}

// Revoke ends the login behind a token at the instance's revocation endpoint
// (RFC 7009). The instance ends the whole login, whichever of its tokens is
// sent. An unknown or already revoked token counts as revoked.
func (c *Client) Revoke(ctx context.Context, m *Metadata, token, hint string) error {
	if m.RevocationEndpoint == "" {
		return errs.New(errs.ExitGeneral, "CLI.AUTH.NO_REVOCATION", "%s offers no token revocation", c.Origin)
	}
	form := url.Values{}
	form.Set("token", token)
	form.Set("client_id", ClientID)
	if hint != "" {
		form.Set("token_type_hint", hint)
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.RevocationEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		c.headers(req)
		resp, err := c.http().Do(req)
		if err != nil {
			return errs.New(errs.ExitGeneral, "CLI.NETWORK", "reach %s: %v", c.Origin, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt < httpx.MaxRetries {
			if d, ok := httpx.RetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				if err := httpx.Sleep(ctx, d); err != nil {
					return err
				}
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			return errs.FromResponse(resp.StatusCode, body)
		}
		return nil
	}
}

func (c *Client) token(ctx context.Context, m *Metadata, form url.Values) (*Tokens, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		c.headers(req)
		resp, err := c.http().Do(req)
		if err != nil {
			return nil, errs.New(errs.ExitGeneral, "CLI.NETWORK", "reach %s: %v", c.Origin, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt < httpx.MaxRetries {
			if d, ok := httpx.RetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				if err := httpx.Sleep(ctx, d); err != nil {
					return nil, err
				}
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			e := errs.FromResponse(resp.StatusCode, body)
			if e.Exit != errs.ExitRateLimited && e.Exit != errs.ExitServer {
				e.Exit = errs.ExitAuth
			}
			return nil, e
		}
		var tr tokenResponse
		if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
			return nil, errs.Auth("CLI.AUTH.TOKEN_RESPONSE", "unexpected token response from %s", c.Origin)
		}
		if !strings.EqualFold(tr.TokenType, "bearer") {
			return nil, errs.Auth("CLI.AUTH.TOKEN_RESPONSE", "unexpected token type %q", tr.TokenType)
		}
		exp := time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		if tr.ExpiresIn <= 0 {
			exp = time.Now().Add(5 * time.Minute)
		}
		return &Tokens{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, ExpiresAt: exp}, nil
	}
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) headers(req *http.Request) {
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
}
