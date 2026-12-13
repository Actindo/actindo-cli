// Package auth signs in to a coreAI instance with authorization code + PKCE,
// stores the tokens in the OS keychain and refreshes them.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"
)

// Tokens are one profile's OAuth tokens.
type Tokens struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// ErrNoTokens means the profile is not signed in.
var ErrNoTokens = errors.New("not signed in")

// Store keeps tokens per profile.
type Store interface {
	Get(profile string) (*Tokens, error)
	Set(profile string, t *Tokens) error
	Delete(profile string) error
}

const keyringService = "actindo-cli"

// KeyringStore stores tokens in the OS keychain: macOS Keychain, Windows
// Credential Manager or the Linux Secret Service.
type KeyringStore struct{}

// Get implements Store.
func (KeyringStore) Get(profile string) (*Tokens, error) {
	raw, err := keyring.Get(keyringService, profile)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNoTokens
	}
	if err != nil {
		return nil, keychainError(err)
	}
	var t Tokens
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, fmt.Errorf("read tokens from the keychain: %w", err)
	}
	return &t, nil
}

// Set implements Store.
func (KeyringStore) Set(profile string, t *Tokens) error {
	raw, err := json.Marshal(t) //nolint:gosec // G117: the tokens are written to the keychain or a 0600 file on purpose
	if err != nil {
		return err
	}
	if err := keyring.Set(keyringService, profile, string(raw)); err != nil {
		return keychainError(err)
	}
	return nil
}

// Delete implements Store.
func (KeyringStore) Delete(profile string) error {
	err := keyring.Delete(keyringService, profile)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	if err != nil {
		return keychainError(err)
	}
	return nil
}

func keychainError(err error) error {
	return fmt.Errorf("OS keychain unavailable (%w); on a machine without one, set ACTINDO_TOKEN_STORE=file "+
		"to keep tokens in a file readable only by you", err)
}

// FileStore keeps tokens in files with mode 0600. It is used only when
// ACTINDO_TOKEN_STORE=file, for machines without a keychain.
type FileStore struct{ Dir string }

func (s FileStore) path(profile string) string {
	return filepath.Join(s.Dir, "tokens", profile+".json")
}

// Get implements Store.
func (s FileStore) Get(profile string) (*Tokens, error) {
	raw, err := os.ReadFile(s.path(profile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoTokens
	}
	if err != nil {
		return nil, err
	}
	var t Tokens
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// Set implements Store.
func (s FileStore) Set(profile string, t *Tokens) error {
	raw, err := json.Marshal(t) //nolint:gosec // G117: the tokens are written to the keychain or a 0600 file on purpose
	if err != nil {
		return err
	}
	p := s.path(profile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Delete implements Store.
func (s FileStore) Delete(profile string) error {
	err := os.Remove(s.path(profile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// DefaultStore returns the keychain store, or the file store when
// ACTINDO_TOKEN_STORE=file.
func DefaultStore(configDir string) Store {
	if os.Getenv("ACTINDO_TOKEN_STORE") == "file" {
		return FileStore{Dir: configDir}
	}
	return KeyringStore{}
}
