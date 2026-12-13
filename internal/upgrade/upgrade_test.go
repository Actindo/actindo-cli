package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		n string
		b []byte
	}{{"LICENSE", []byte("license")}, {name, content}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.n, Mode: 0o755, Size: int64(len(f.b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(f.b)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func releaseServer(t *testing.T, archive []byte, sum string) *httptest.Server {
	asset := AssetName("linux", "amd64")
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v1.4.0", http.StatusFound)
	})
	mux.HandleFunc("/releases/download/v1.4.0/"+asset, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("/releases/download/v1.4.0/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  other.zip\n%s  %s\n", sum, sum, asset)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDownloadVerifiesChecksum(t *testing.T) {
	archive := tarGz(t, "actindo", []byte("new binary"))
	s := sha256.Sum256(archive)
	srv := releaseServer(t, archive, hex.EncodeToString(s[:]))
	u := &Updater{BaseURL: srv.URL + "/releases", GOOS: "linux", GOARCH: "amd64"}
	tag, err := u.Latest(context.Background())
	if err != nil || tag != "v1.4.0" {
		t.Fatalf("%q %v", tag, err)
	}
	bin, err := u.Download(context.Background(), tag)
	if err != nil || string(bin) != "new binary" {
		t.Fatalf("%q %v", bin, err)
	}

	bad := releaseServer(t, archive, hex.EncodeToString(make([]byte, 32)))
	u.BaseURL = bad.URL + "/releases"
	if _, err := u.Download(context.Background(), tag); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
	if _, err := u.Download(context.Background(), "v9.9.9"); err == nil {
		t.Fatal("missing release accepted")
	}
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "actindo")
	_ = os.WriteFile(exe, []byte("old"), 0o755)
	for _, goos := range []string{"linux", "windows"} {
		if err := Replace(exe, []byte("new-"+goos), goos); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(exe); string(b) != "new-"+goos {
			t.Fatalf("%s: %q", goos, b)
		}
	}
	// Windows has no executable bit.
	if fi, _ := os.Stat(exe); runtime.GOOS != "windows" && fi.Mode().Perm()&0o100 == 0 {
		t.Fatal("not executable")
	}
}

func TestNormalizeTag(t *testing.T) {
	if v, err := NormalizeTag("1.4.0"); err != nil || v != "v1.4.0" {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := NormalizeTag("latest; rm"); err == nil {
		t.Fatal("bad version accepted")
	}
}
