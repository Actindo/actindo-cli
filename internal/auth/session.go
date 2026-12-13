package auth

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/actindo/actindo-cli/internal/errs"
)

// refreshMargin is how long before expiry an access token is refreshed.
const refreshMargin = 60 * time.Second

// Session hands out a valid access token for one profile and refreshes it
// when needed. Refreshes are serialized across processes with a lock file.
type Session struct {
	Profile string
	Client  *Client
	Store   Store
	LockDir string
	Now     func() time.Time

	mu     sync.Mutex
	tokens *Tokens
}

func (s *Session) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Session) notSignedIn() error {
	return errs.Auth("CLI.AUTH.NOT_SIGNED_IN", "profile %q is not signed in; run: actindo login https://<prefix>.actindo.com", s.Profile)
}

// AccessToken returns an access token that is valid for at least a minute.
func (s *Session) AccessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		t, err := s.Store.Get(s.Profile)
		if errors.Is(err, ErrNoTokens) {
			return "", s.notSignedIn()
		}
		if err != nil {
			return "", err
		}
		s.tokens = t
	}
	if s.now().Add(refreshMargin).Before(s.tokens.ExpiresAt) {
		return s.tokens.AccessToken, nil
	}
	return s.refreshLocked(ctx, s.tokens.AccessToken)
}

// Refresh replaces an access token the server refused. If another process
// already refreshed it, its token is used instead.
func (s *Session) Refresh(ctx context.Context, refused string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked(ctx, refused)
}

func (s *Session) refreshLocked(ctx context.Context, stale string) (string, error) {
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	unlock, err := lock(lctx, s.LockDir, "refresh-"+s.Profile)
	if err != nil {
		return "", err
	}
	defer unlock()
	// Another process may have refreshed while we waited for the lock.
	t, err := s.Store.Get(s.Profile)
	if errors.Is(err, ErrNoTokens) {
		return "", s.notSignedIn()
	}
	if err != nil {
		return "", err
	}
	if t.AccessToken != stale && s.now().Add(refreshMargin).Before(t.ExpiresAt) {
		s.tokens = t
		return t.AccessToken, nil
	}
	if t.RefreshToken == "" {
		return "", errs.Auth("CLI.AUTH.LOGIN_EXPIRED", "the login has expired; sign in again with: actindo login %s", s.Client.Origin)
	}
	m, err := s.Client.Discover(ctx)
	if err != nil {
		return "", err
	}
	nt, err := s.Client.Refresh(ctx, m, t.RefreshToken)
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && e.Problem.Code == "CLI.AUTH.LOGIN_EXPIRED" {
			_ = s.Store.Delete(s.Profile)
		}
		return "", err
	}
	if err := s.Store.Set(s.Profile, nt); err != nil {
		return "", err
	}
	s.tokens = nt
	return nt.AccessToken, nil
}

// Tokens returns the stored tokens without refreshing them.
func (s *Session) Tokens() (*Tokens, error) {
	t, err := s.Store.Get(s.Profile)
	if errors.Is(err, ErrNoTokens) {
		return nil, s.notSignedIn()
	}
	return t, err
}
