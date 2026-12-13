package spec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Module is one entry of the instance's module list.
type Module struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// ViewETag is the ETag of the module's examples-free view, as the
	// module list reports it; empty from /docs/swagger-config.
	ViewETag string `json:"-"`
}

// ErrUnknownModule is returned when the instance serves no view for a module.
var ErrUnknownModule = errors.New("unknown module")

// Source loads the module list and the per-module OpenAPI views of one
// instance, caching them on disk and revalidating them with ETags.
type Source struct {
	Origin    string // e.g. https://shop.actindo.com
	HTTP      *http.Client
	CacheDir  string        // per-host cache directory; empty disables the cache
	MaxAge    time.Duration // how long a cached copy is used without revalidating
	UserAgent string
	Now       func() time.Time

	// viewETags holds the view ETags of the last module list read from
	// /docs/modules, by module key.
	viewETags map[string]string
}

type cacheMeta struct {
	ETag      string    `json:"etag,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	// Absent records that the instance does not serve the document.
	Absent bool `json:"absent,omitempty"`
}

const (
	moduleListPath    = "/docs/modules"
	swaggerConfigPath = "/docs/swagger-config"
)

var (
	moduleURL = regexp.MustCompile(`^/docs/modules/([A-Za-z0-9._-]+)/json$`)
	moduleKey = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Modules returns the instance's listed modules, sorted by key. It reads
// /docs/modules (labels, descriptions and view ETags) and falls back to
// /docs/swagger-config on an instance that does not serve it.
func (s *Source) Modules(ctx context.Context) ([]Module, error) {
	data, err := s.load(ctx, moduleListPath, "module-list.json")
	if err == nil {
		mods, perr := ParseModuleList(data)
		if perr == nil {
			s.viewETags = map[string]string{}
			for _, m := range mods {
				s.viewETags[m.Key] = m.ViewETag
			}
			return mods, nil
		}
	}
	data, err = s.load(ctx, swaggerConfigPath, "swagger-config.json")
	if err != nil {
		return nil, err
	}
	return ParseSwaggerConfig(data)
}

// ParseModuleList reads the module list from /docs/modules.
func ParseModuleList(data []byte) ([]Module, error) {
	var list struct {
		Modules []struct {
			Key         string `json:"key"`
			Label       string `json:"label"`
			Description string `json:"description"`
			URL         string `json:"url"`
			ETag        string `json:"etag"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("decode module list: %w", err)
	}
	if list.Modules == nil {
		return nil, fmt.Errorf("decode module list: no modules")
	}
	var mods []Module
	for _, m := range list.Modules {
		if !moduleKey.MatchString(m.Key) {
			continue
		}
		name := m.Label
		if name == "" {
			name = m.Key
		}
		mods = append(mods, Module{Key: m.Key, Name: name, Description: strings.TrimSpace(m.Description), ViewETag: m.ETag})
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Key < mods[j].Key })
	return mods, nil
}

// ParseSwaggerConfig reads the module list from /docs/swagger-config.
func ParseSwaggerConfig(data []byte) ([]Module, error) {
	var cfg struct {
		URLs []struct {
			URL  string `json:"url"`
			Name string `json:"name"`
		} `json:"urls"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode module list: %w", err)
	}
	var mods []Module
	for _, u := range cfg.URLs {
		m := moduleURL.FindStringSubmatch(u.URL)
		if m == nil {
			continue
		}
		mods = append(mods, Module{Key: m[1], Name: u.Name})
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Key < mods[j].Key })
	return mods, nil
}

// View returns the OpenAPI view of a module. Without examples it is the
// contract the command tree is built from; with examples it feeds --describe.
func (s *Source) View(ctx context.Context, module string, examples bool) ([]byte, error) {
	if !moduleKey.MatchString(module) {
		return nil, ErrUnknownModule
	}
	p := "/docs/modules/" + module + "/json"
	file := filepath.Join("modules", module+".json")
	if !examples {
		p += "?examples=false"
		if data := s.currentView(file, s.viewETags[module]); data != nil {
			return data, nil
		}
	} else {
		file = filepath.Join("modules", module+".examples.json")
	}
	return s.load(ctx, p, file)
}

// currentView returns the cached view when its ETag is the one the module
// list just reported, so the view needs no request of its own.
func (s *Source) currentView(file, etag string) []byte {
	if s.CacheDir == "" || etag == "" {
		return nil
	}
	var meta cacheMeta
	raw, err := os.ReadFile(filepath.Join(s.CacheDir, file+".meta"))
	if err != nil || json.Unmarshal(raw, &meta) != nil || meta.ETag != etag {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(s.CacheDir, file))
	if err != nil {
		return nil
	}
	meta.CheckedAt = s.now()
	s.store(file, nil, meta)
	return data
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// load returns a document from the cache when it is fresh, revalidates it
// with If-None-Match when it is stale, and falls back to a stale copy when
// the instance cannot be reached.
func (s *Source) load(ctx context.Context, path, file string) ([]byte, error) {
	now := s.now
	var cached []byte
	var meta cacheMeta
	if s.CacheDir != "" {
		cached, _ = os.ReadFile(filepath.Join(s.CacheDir, file))
		if raw, err := os.ReadFile(filepath.Join(s.CacheDir, file+".meta")); err == nil {
			_ = json.Unmarshal(raw, &meta)
		}
		fresh := now().Sub(meta.CheckedAt) < s.MaxAge
		if meta.Absent && fresh {
			return nil, ErrUnknownModule
		}
		if cached != nil && !meta.Absent && fresh {
			return cached, nil
		}
		if meta.Absent {
			cached = nil
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Origin+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if s.UserAgent != "" {
		req.Header.Set("User-Agent", s.UserAgent)
	}
	if cached != nil && meta.ETag != "" {
		req.Header.Set("If-None-Match", meta.ETag)
	}
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if cached != nil {
			return cached, nil
		}
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified && cached != nil:
		meta.CheckedAt = now()
		s.store(file, nil, meta)
		return cached, nil
	case resp.StatusCode == http.StatusNotFound:
		s.store(file, nil, cacheMeta{CheckedAt: now(), Absent: true})
		return nil, ErrUnknownModule
	case resp.StatusCode != http.StatusOK:
		if cached != nil {
			return cached, nil
		}
		return nil, fmt.Errorf("load %s: HTTP %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	s.store(file, body, cacheMeta{ETag: resp.Header.Get("ETag"), CheckedAt: now()})
	return body, nil
}

func (s *Source) store(file string, body []byte, meta cacheMeta) {
	if s.CacheDir == "" {
		return
	}
	target := filepath.Join(s.CacheDir, file)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return
	}
	if body != nil {
		if writeAtomic(target, body) != nil {
			return
		}
	}
	raw, _ := json.Marshal(meta)
	_ = writeAtomic(target+".meta", raw)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// HostCacheDir returns the cache directory for one instance origin.
func HostCacheDir(base, origin string) string {
	u, err := url.Parse(origin)
	host := origin
	if err == nil && u.Host != "" {
		host = u.Host
	}
	host = strings.NewReplacer(":", "_", "/", "_", "\\", "_").Replace(host)
	return filepath.Join(base, "specs", host)
}
