// Package mcpconfig writes the MCP server entry of a coreAI tenant into the
// configuration of Claude Code (.mcp.json) and Codex (config.toml).
package mcpconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/actindo/actindo-cli/internal/errs"
)

// Endpoint is the tenant's streamable-HTTP MCP endpoint path.
const Endpoint = "/api/v1/mcp"

// Clients the command supports.
const (
	Claude = "claude"
	Codex  = "codex"
)

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Entry is one MCP server entry.
type Entry struct {
	Name string
	URL  string
}

// NewEntry returns the entry for a tenant origin. The default name is
// actindo-<prefix>, from the first label of the host.
func NewEntry(origin, name string) (Entry, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return Entry{}, errs.Usage("invalid host %q", origin)
	}
	if name == "" {
		name = "actindo-" + strings.ToLower(strings.SplitN(u.Hostname(), ".", 2)[0])
	}
	if !validName.MatchString(name) {
		return Entry{}, errs.Usage("invalid server name %q: use letters, digits, '-' and '_'", name)
	}
	return Entry{Name: name, URL: origin + Endpoint}, nil
}

// ClaudeSnippet returns the .mcp.json document with only this entry.
func ClaudeSnippet(e Entry) string {
	b, _ := json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{e.Name: claudeServer(e)},
	}, "", "  ")
	return string(b) + "\n"
}

func claudeServer(e Entry) any {
	return struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	}{"http", e.URL}
}

// CodexSnippet returns the config.toml table for this entry.
func CodexSnippet(e Entry) string {
	return fmt.Sprintf("[mcp_servers.%s]\nurl = %s\n", e.Name, strconv.Quote(e.URL))
}

// NextStep tells the user how the MCP client signs in.
func NextStep(client string, e Entry) string {
	if client == Codex {
		return fmt.Sprintf("Next: sign in with `codex mcp login %s`. Codex opens the tenant's sign-in, where you can restrict the login.", e.Name)
	}
	return fmt.Sprintf("Next: start Claude Code in this directory, approve the server %q, and sign in with /mcp "+
		"(or `claude mcp login %s`). The tenant's sign-in lets you restrict the login.", e.Name, e.Name)
}

// ErrExists is returned when an entry of the same name exists and force is off.
var ErrExists = errors.New("entry exists")

// ClaudePath is .mcp.json in the current directory.
func ClaudePath() string { return ".mcp.json" }

// CodexPath is $CODEX_HOME/config.toml, by default ~/.codex/config.toml.
func CodexPath() (string, error) {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return filepath.Join(h, "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex", "config.toml"), nil
}

// MergeClaude merges the entry into an .mcp.json document. Other servers and
// top-level keys keep their content and order.
func MergeClaude(doc []byte, e Entry, force bool) ([]byte, error) {
	top := &object{}
	if len(bytes.TrimSpace(doc)) > 0 {
		if err := top.decode(doc); err != nil {
			return nil, fmt.Errorf("read .mcp.json: %w", err)
		}
	}
	servers := &object{}
	if raw, ok := top.get("mcpServers"); ok {
		if err := servers.decode(raw); err != nil {
			return nil, fmt.Errorf("read .mcp.json: mcpServers: %w", err)
		}
	}
	if _, ok := servers.get(e.Name); ok && !force {
		return nil, ErrExists
	}
	entry, _ := json.Marshal(claudeServer(e))
	servers.set(e.Name, entry)
	top.set("mcpServers", servers.encode())
	var out bytes.Buffer
	if err := json.Indent(&out, top.encode(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// MergeCodex merges the entry into a Codex config.toml. The document is
// edited as text so comments, other servers and settings stay as they are;
// an existing table of the same name (with its sub-tables) is replaced.
func MergeCodex(doc []byte, e Entry, force bool) ([]byte, error) {
	var parsed map[string]any
	if err := toml.Unmarshal(doc, &parsed); err != nil {
		return nil, fmt.Errorf("read config.toml: %w", err)
	}
	exists := false
	if servers, ok := parsed["mcp_servers"].(map[string]any); ok {
		_, exists = servers[e.Name]
	}
	text := string(doc)
	if exists {
		if !force {
			return nil, ErrExists
		}
		var removed bool
		text, removed = removeTable(text, e.Name)
		if !removed {
			return nil, fmt.Errorf("config.toml defines mcp_servers.%s in a form this command cannot replace; edit it by hand", e.Name)
		}
	}
	text = strings.TrimRight(text, "\n")
	if text != "" {
		text += "\n\n"
	}
	text += CodexSnippet(e)
	var check map[string]any
	if err := toml.Unmarshal([]byte(text), &check); err != nil {
		return nil, fmt.Errorf("merged config.toml does not parse: %w", err)
	}
	return []byte(text), nil
}

var tableHeader = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(#.*)?$`)

// removeTable removes [mcp_servers.<name>] and its sub-tables.
func removeTable(text, name string) (string, bool) {
	lines := strings.SplitAfter(text, "\n")
	var out []string
	skipping, removed := false, false
	for _, line := range lines {
		if m := tableHeader.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
			skipping = belongs(m[1], name)
			removed = removed || skipping
		}
		if !skipping {
			out = append(out, line)
		}
	}
	return strings.Join(out, ""), removed
}

func belongs(key, name string) bool {
	parts := splitKey(key)
	return len(parts) >= 2 && parts[0] == "mcp_servers" && parts[1] == name
}

// splitKey splits a dotted TOML key, honouring quotes.
func splitKey(key string) []string {
	var parts []string
	var cur strings.Builder
	quote := rune(0)
	for _, r := range key {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '.':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(parts, strings.TrimSpace(cur.String()))
}

// WriteFile writes data atomically, keeping the file's mode.
func WriteFile(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tmp := path + ".actindo-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadFile reads a file; a missing file is empty.
func ReadFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// object is a JSON object that keeps its key order.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func (o *object) decode(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("not a JSON object")
	}
	o.vals = map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		o.set(k, v)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON object")
	}
	return nil
}

func (o *object) get(k string) (json.RawMessage, bool) {
	v, ok := o.vals[k]
	return v, ok
}

func (o *object) set(k string, v json.RawMessage) {
	if o.vals == nil {
		o.vals = map[string]json.RawMessage{}
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) encode() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes()
}
