// Package api sends authenticated requests to a coreAI instance.
package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/httpx"
)

// TokenSource hands out access tokens.
type TokenSource interface {
	AccessToken(ctx context.Context) (string, error)
	Refresh(ctx context.Context, refused string) (string, error)
}

// Client sends requests to one instance.
type Client struct {
	Origin    string
	HTTP      *http.Client
	Tokens    TokenSource
	UserAgent string
	// Verbose, when set, receives one line per request and response.
	Verbose io.Writer
}

// Request is one API call.
type Request struct {
	Method      string // GET, QUERY, POST, …
	Path        string // starts with /
	Query       url.Values
	Body        []byte
	ContentType string
	Header      http.Header
}

// Response is a successful API response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// URL returns the full request URL.
func (c *Client) URL(r *Request) string {
	u := c.Origin + r.Path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	return u
}

// Do sends the request. A 401 is retried once with a refreshed token, a 429
// after Retry-After up to httpx.MaxRetries times. A status of 400 or more is
// returned as *errs.Error.
func (c *Client) Do(ctx context.Context, r *Request) (*Response, error) {
	token, err := c.Tokens.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	refreshed := false
	for attempt := 0; ; attempt++ {
		resp, err := c.send(ctx, r, token)
		if err != nil {
			return nil, err
		}
		switch {
		case resp.Status == http.StatusUnauthorized && !refreshed:
			refreshed = true
			token, err = c.Tokens.Refresh(ctx, token)
			if err != nil {
				return nil, err
			}
			continue
		case resp.Status == http.StatusTooManyRequests && attempt < httpx.MaxRetries:
			if d, ok := httpx.RetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				c.logf("429: retrying in %s", d)
				if err := httpx.Sleep(ctx, d); err != nil {
					return nil, err
				}
				continue
			}
		}
		if resp.Status >= 400 {
			return nil, errs.FromResponse(resp.Status, resp.Body)
		}
		return resp, nil
	}
}

func (c *Client) send(ctx context.Context, r *Request, token string) (*Response, error) {
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, c.URL(r), body)
	if err != nil {
		return nil, errs.Usage("invalid request: %v", err)
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json, application/problem+json;q=0.9, */*;q=0.1")
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if r.Body != nil {
		ct := r.ContentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	c.logf("> %s %s", r.Method, req.URL.String())
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, errs.New(errs.ExitGeneral, "CLI.NETWORK", "%s %s: %v", r.Method, redact(req.URL), err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errs.New(errs.ExitGeneral, "CLI.NETWORK", "read response: %v", err)
	}
	c.logf("< %d %s (%s, %d bytes)", resp.StatusCode, http.StatusText(resp.StatusCode), time.Since(start).Round(time.Millisecond), len(data))
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

func (c *Client) logf(format string, args ...any) {
	if c.Verbose != nil {
		_, _ = fmt.Fprintf(c.Verbose, format+"\n", args...)
	}
}

func redact(u *url.URL) string {
	return strings.SplitN(u.String(), "?", 2)[0]
}
