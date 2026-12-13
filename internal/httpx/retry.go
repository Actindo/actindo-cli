// Package httpx holds HTTP helpers shared by the API and OAuth clients.
package httpx

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// MaxRetries is how often a 429 is retried after Retry-After.
const MaxRetries = 3

// MaxRetryWait caps one wait; a longer Retry-After is not waited for.
const MaxRetryWait = 60 * time.Second

// Sleep is replaced in tests.
var Sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RetryAfter parses a Retry-After header (seconds or an HTTP date). ok is
// false when the wait is longer than MaxRetryWait.
func RetryAfter(v string, now time.Time) (d time.Duration, ok bool) {
	v = strings.TrimSpace(v)
	switch v {
	case "":
		d = time.Second
	default:
		if secs, err := strconv.ParseFloat(v, 64); err == nil {
			d = time.Duration(secs * float64(time.Second))
		} else if t, err := http.ParseTime(v); err == nil {
			d = t.Sub(now)
		} else {
			d = time.Second
		}
	}
	if d < 0 {
		d = 0
	}
	return d, d <= MaxRetryWait
}
