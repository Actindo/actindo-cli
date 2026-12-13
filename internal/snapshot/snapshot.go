// Package snapshot holds the bundled, trimmed OpenAPI views of every coreAI
// module. They serve --help when no instance is configured or reachable; they
// never drive a request.
package snapshot

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/actindo/actindo-cli/internal/spec"
)

//go:embed snapshot.json.gz
var compressed []byte

// Data is the decoded snapshot.
type Data struct {
	Modules []spec.Module              `json:"modules"`
	Views   map[string]json.RawMessage `json:"views"`
}

var (
	once    sync.Once
	decoded *Data
	loadErr error
)

// Load decodes the bundled snapshot.
func Load() (*Data, error) {
	once.Do(func() {
		decoded, loadErr = Decode(compressed)
	})
	return decoded, loadErr
}

// Decode reads a gzip-compressed snapshot.
func Decode(gz []byte) (*Data, error) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var d Data
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return &d, nil
}

// Encode writes a gzip-compressed snapshot.
func Encode(d *Data) ([]byte, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
