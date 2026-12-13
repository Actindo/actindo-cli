package auth

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/actindo/actindo-cli/internal/errs"
)

// Loopback receives the authorization response on
// http://127.0.0.1:<random port>/callback (RFC 8252).
type Loopback struct {
	RedirectURI string
	listener    net.Listener
	server      *http.Server
	result      chan callbackResult
}

type callbackResult struct {
	code string
	err  error
}

// StartLoopback listens on a random loopback port.
func StartLoopback(state, issuer string) (*Loopback, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on a loopback port: %w", err)
	}
	l := &Loopback{
		RedirectURI: fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port),
		listener:    ln,
		result:      make(chan callbackResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		code, err := checkResponse(r.URL.Query(), state, issuer)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, page, "Sign-in failed", html.EscapeString(err.Error()))
		} else {
			_, _ = fmt.Fprintf(w, page, "Signed in", "You can close this tab and return to the terminal.")
		}
		select {
		case l.result <- callbackResult{code, err}:
		default:
		}
	})
	l.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = l.server.Serve(ln) }()
	return l, nil
}

const page = `<!doctype html><html><head><meta charset="utf-8"><title>actindo CLI</title></head>` +
	`<body style="font-family:system-ui,sans-serif;margin:4rem auto;max-width:32rem"><h1>%s</h1><p>%s</p></body></html>`

// Wait returns the authorization code.
func (l *Loopback) Wait(ctx context.Context) (string, error) {
	defer l.Close()
	select {
	case r := <-l.result:
		return r.code, r.err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errs.Auth("CLI.AUTH.TIMEOUT", "sign-in was not completed in time")
		}
		return "", ctx.Err()
	}
}

// Close stops the listener.
func (l *Loopback) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.server.Shutdown(ctx)
}

// checkResponse validates an authorization response (RFC 6749 §4.1.2,
// RFC 9207 iss).
func checkResponse(q url.Values, state, issuer string) (string, error) {
	if e := q.Get("error"); e != "" {
		detail := q.Get("error_description")
		if detail == "" {
			detail = e
		}
		code := errs.ExitAuth
		return "", &errs.Error{Exit: code, Problem: errs.Problem{Code: "OAUTH." + e, Detail: detail}}
	}
	if q.Get("state") != state {
		return "", errs.Auth("CLI.AUTH.STATE_MISMATCH", "the sign-in response does not belong to this sign-in (state mismatch)")
	}
	if iss := q.Get("iss"); iss != "" && issuer != "" && strings.TrimSuffix(iss, "/") != strings.TrimSuffix(issuer, "/") {
		return "", errs.Auth("CLI.AUTH.ISSUER_MISMATCH", "the sign-in response comes from %q, not %q", iss, issuer)
	}
	code := q.Get("code")
	if code == "" {
		return "", errs.Auth("CLI.AUTH.NO_CODE", "the sign-in response carries no code")
	}
	return code, nil
}

// ParsePasted reads what the user pasted after a --no-browser sign-in: the
// code shown on the paste-code page, or the whole URL of that page.
func ParsePasted(input, state, issuer string) (string, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", errs.Auth("CLI.AUTH.NO_CODE", "no code was pasted")
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "?") {
		u, err := url.Parse(s)
		if err != nil {
			return "", errs.Auth("CLI.AUTH.NO_CODE", "cannot read the pasted URL")
		}
		return checkResponse(u.Query(), state, issuer)
	}
	if strings.ContainsAny(s, " \t") {
		return "", errs.Auth("CLI.AUTH.NO_CODE", "the pasted code contains spaces")
	}
	return s, nil
}
