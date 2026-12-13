// Package upgrade replaces the running binary with a release from GitHub
// Releases, after checking its SHA-256 checksum.
package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/actindo/actindo-cli/internal/errs"
)

// DefaultBaseURL is where releases are published. ACTINDO_RELEASES_URL
// overrides it (tests, mirrors).
const DefaultBaseURL = "https://github.com/actindo/actindo-cli/releases"

// ChecksumsFile is the name of the release's checksum file.
const ChecksumsFile = "checksums.txt"

// Updater downloads and installs releases.
type Updater struct {
	BaseURL   string
	HTTP      *http.Client
	UserAgent string
	GOOS      string
	GOARCH    string
}

// New returns an updater for this platform.
func New(client *http.Client, userAgent string) *Updater {
	base := os.Getenv("ACTINDO_RELEASES_URL")
	if base == "" {
		base = DefaultBaseURL
	}
	return &Updater{BaseURL: strings.TrimRight(base, "/"), HTTP: client, UserAgent: userAgent, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

// AssetName is the archive name for a platform, e.g. actindo_linux_amd64.tar.gz.
func AssetName(goos, goarch string) string {
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("actindo_%s_%s.%s", goos, goarch, ext)
}

// Release tags are plain versions without a "v" prefix: 1.4.0.
var tagPattern = regexp.MustCompile(`^\d+\.\d+\.\d+([-+][0-9A-Za-z.-]+)?$`)

// NormalizeTag turns a version such as "1.4.0" (or "v1.4.0") into its
// release tag, "1.4.0".
func NormalizeTag(v string) (string, error) {
	v = strings.TrimPrefix(v, "v")
	if !tagPattern.MatchString(v) {
		return "", errs.Usage("invalid version %q, expected e.g. 1.4.0", v)
	}
	return v, nil
}

// Latest returns the tag of the latest release, read from the redirect of
// <base>/latest.
func (u *Updater) Latest(ctx context.Context) (string, error) {
	client := *u.client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.BaseURL+"/latest", nil)
	if err != nil {
		return "", err
	}
	u.headers(req)
	resp, err := client.Do(req)
	if err != nil {
		return "", errs.New(errs.ExitGeneral, "CLI.NETWORK", "find the latest release: %v", err)
	}
	_ = resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode < 300 || resp.StatusCode > 399 || loc == "" {
		return "", errs.New(errs.ExitGeneral, "CLI.UPGRADE.NO_RELEASE", "no release found at %s (HTTP %d)", u.BaseURL, resp.StatusCode)
	}
	tag := path.Base(strings.TrimRight(loc, "/"))
	if !tagPattern.MatchString(tag) {
		return "", errs.New(errs.ExitGeneral, "CLI.UPGRADE.NO_RELEASE", "unexpected latest release %q", tag)
	}
	return tag, nil
}

// Download fetches the archive for a tag, checks it against the release's
// checksum file and returns the binary inside it.
func (u *Updater) Download(ctx context.Context, tag string) ([]byte, error) {
	asset := AssetName(u.GOOS, u.GOARCH)
	sums, err := u.get(ctx, tag, ChecksumsFile)
	if err != nil {
		return nil, err
	}
	want, err := FindChecksum(sums, asset)
	if err != nil {
		return nil, err
	}
	archive, err := u.get(ctx, tag, asset)
	if err != nil {
		return nil, err
	}
	if err := Verify(archive, want); err != nil {
		return nil, err
	}
	bin := "actindo"
	if u.GOOS == "windows" {
		bin += ".exe"
	}
	if u.GOOS == "windows" {
		return extractZip(archive, bin)
	}
	return extractTarGz(archive, bin)
}

func (u *Updater) get(ctx context.Context, tag, name string) ([]byte, error) {
	url := u.BaseURL + "/download/" + tag + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	u.headers(req)
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, errs.New(errs.ExitGeneral, "CLI.NETWORK", "download %s: %v", name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errs.New(errs.ExitNotFound, "CLI.UPGRADE.NOT_FOUND", "release %s has no %s", tag, name)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errs.New(errs.ExitGeneral, "CLI.UPGRADE.DOWNLOAD", "download %s: HTTP %d", name, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// FindChecksum reads the SHA-256 of a file from a sha256sum-style list.
func FindChecksum(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", errs.New(errs.ExitGeneral, "CLI.UPGRADE.NO_CHECKSUM", "the checksum file lists no %s", name)
}

// Verify checks data against a hex SHA-256.
func Verify(data []byte, wantHex string) error {
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != wantHex {
		return errs.New(errs.ExitGeneral, "CLI.UPGRADE.CHECKSUM_MISMATCH", "checksum mismatch: expected %s, got %s", wantHex, got)
	}
	return nil
}

func extractTarGz(archive []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == name {
			return io.ReadAll(io.LimitReader(tr, 512<<20))
		}
	}
	return nil, fmt.Errorf("archive has no %s", name)
}

func extractZip(archive []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if path.Base(f.Name) == name && !f.FileInfo().IsDir() {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			return io.ReadAll(io.LimitReader(rc, 512<<20))
		}
	}
	return nil, fmt.Errorf("archive has no %s", name)
}

// Replace writes bin over the executable at exe. On Windows the running
// executable cannot be overwritten, so it is moved aside to <exe>.old first;
// CleanupOld removes it on a later start.
func Replace(exe string, bin []byte, goos string) error {
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".actindo-new-*")
	if err != nil {
		return fmt.Errorf("write to %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(bin); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	//nolint:gosec // G302: the new binary must be executable
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	if goos == "windows" {
		old := exe + ".old"
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(tmpName, exe); err != nil {
			_ = os.Rename(old, exe)
			return err
		}
		return nil
	}
	return os.Rename(tmpName, exe)
}

// CleanupOld removes the executable a Windows upgrade moved aside.
func CleanupOld() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func (u *Updater) client() *http.Client {
	if u.HTTP != nil {
		return u.HTTP
	}
	return http.DefaultClient
}

func (u *Updater) headers(req *http.Request) {
	if u.UserAgent != "" {
		req.Header.Set("User-Agent", u.UserAgent)
	}
}
