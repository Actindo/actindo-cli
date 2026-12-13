// Package errs defines the CLI's error classes, their exit codes and the
// problem+json form errors are printed in.
package errs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Exit codes, one per error class. Documented in README.md.
const (
	ExitOK          = 0
	ExitGeneral     = 1 // anything not covered below, e.g. the network
	ExitUsage       = 2 // invalid command, flag or argument
	ExitAuth        = 3 // not signed in, login expired, 401, 403
	ExitNotFound    = 4 // 404
	ExitConflict    = 5 // 409
	ExitValidation  = 6 // 400, 413, 422
	ExitRateLimited = 7 // 429 after the retries
	ExitServer      = 8 // 5xx
)

// Problem is an RFC 9457 problem detail, as coreAI returns it.
type Problem struct {
	Type    string          `json:"type,omitempty"`
	Title   string          `json:"title,omitempty"`
	Status  int             `json:"status,omitempty"`
	Code    string          `json:"code"`
	Detail  string          `json:"detail,omitempty"`
	Context json.RawMessage `json:"context,omitempty"`
}

// Error is an error with an exit code and a problem body.
type Error struct {
	Exit    int
	Problem Problem
}

func (e *Error) Error() string {
	if e.Problem.Detail != "" {
		return e.Problem.Code + ": " + e.Problem.Detail
	}
	return e.Problem.Code
}

// New returns a CLI-side error.
func New(exit int, code, format string, args ...any) *Error {
	return &Error{Exit: exit, Problem: Problem{Code: code, Detail: fmt.Sprintf(format, args...)}}
}

// Usage returns a usage error.
func Usage(format string, args ...any) *Error {
	return New(ExitUsage, "CLI.USAGE", format, args...)
}

// Auth returns an authentication error.
func Auth(code, format string, args ...any) *Error {
	return New(ExitAuth, code, format, args...)
}

// ExitForStatus maps an HTTP status to an exit code.
func ExitForStatus(status int) int {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ExitAuth
	case status == http.StatusNotFound:
		return ExitNotFound
	case status == http.StatusConflict:
		return ExitConflict
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity:
		return ExitValidation
	case status == http.StatusTooManyRequests:
		return ExitRateLimited
	case status >= 500:
		return ExitServer
	default:
		return ExitGeneral
	}
}

// FromResponse builds an error from a failed HTTP response body.
func FromResponse(status int, body []byte) *Error {
	var p Problem
	if json.Unmarshal(body, &p) != nil || p.Code == "" {
		// Not problem+json (e.g. a proxy page or an OAuth error).
		var oauth struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if json.Unmarshal(body, &oauth) == nil && oauth.Error != "" {
			p = Problem{Code: "OAUTH." + oauth.Error, Detail: oauth.Description}
		} else {
			p = Problem{Code: fmt.Sprintf("HTTP.%d", status), Detail: http.StatusText(status)}
		}
	}
	if p.Status == 0 {
		p.Status = status
	}
	return &Error{Exit: ExitForStatus(status), Problem: p}
}

// Exit returns the exit code for any error.
func Exit(err error) int {
	if err == nil {
		return ExitOK
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Exit
	}
	return ExitGeneral
}

// Write prints an error as one line of compact problem+json.
func Write(w io.Writer, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = &Error{Exit: ExitGeneral, Problem: Problem{Code: "CLI.ERROR", Detail: err.Error()}}
	}
	out := struct {
		Code    string          `json:"code"`
		Detail  string          `json:"detail,omitempty"`
		Status  int             `json:"status,omitempty"`
		Context json.RawMessage `json:"context,omitempty"`
	}{e.Problem.Code, e.Problem.Detail, e.Problem.Status, e.Problem.Context}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
}
