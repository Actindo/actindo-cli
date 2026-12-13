// Package config reads and writes the CLI's profiles.
//
// The file lives at <user config dir>/actindo/config.toml (ACTINDO_CONFIG_DIR
// overrides the directory). Tokens are not stored here but in the OS keychain.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// DefaultProfile is used when neither --profile nor ACTINDO_PROFILE is set.
const DefaultProfile = "default"

// Profile names one coreAI instance and the restriction its login asked for.
type Profile struct {
	Host string `toml:"host"` // origin, e.g. https://shop.actindo.com
	// Restriction preselected at sign-in. The user can narrow it further on
	// the consent screen.
	ReadOnly   bool      `toml:"read_only,omitempty"`
	Scopes     []string  `toml:"scopes,omitempty"`
	SignedInAt time.Time `toml:"signed_in_at,omitzero"`
}

// File is the config file.
type File struct {
	Profiles map[string]*Profile `toml:"profiles"`
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidateProfileName checks a profile name.
func ValidateProfileName(name string) error {
	if !profileName.MatchString(name) {
		return fmt.Errorf("invalid profile name %q: use letters, digits, '.', '_' and '-'", name)
	}
	return nil
}

// Dir returns the configuration directory.
func Dir() (string, error) {
	if d := os.Getenv("ACTINDO_CONFIG_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "actindo"), nil
}

// CacheDir returns the cache directory.
func CacheDir() (string, error) {
	if d := os.Getenv("ACTINDO_CACHE_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "actindo"), nil
}

// Path returns the config file path.
func Path() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.toml"), nil
}

// Load reads the config file; a missing file is an empty config.
func Load() (*File, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	f := &File{Profiles: map[string]*Profile{}}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := toml.Unmarshal(raw, f); err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	if f.Profiles == nil {
		f.Profiles = map[string]*Profile{}
	}
	return f, nil
}

// Save writes the config file.
func (f *File) Save() error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := toml.Marshal(f)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Names returns the profile names, sorted.
func (f *File) Names() []string {
	names := make([]string, 0, len(f.Profiles))
	for n := range f.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ActiveProfile returns the profile name chosen by flag, environment or default.
func ActiveProfile(flag string) string {
	if flag != "" {
		return flag
	}
	if env := os.Getenv("ACTINDO_PROFILE"); env != "" {
		return env
	}
	return DefaultProfile
}
