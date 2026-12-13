package mcpconfig

import (
	"errors"
	"testing"
)

func entry(t *testing.T) Entry {
	e, err := NewEntry("https://shop.actindo.com", "")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestNewEntry(t *testing.T) {
	e := entry(t)
	if e.Name != "actindo-shop" || e.URL != "https://shop.actindo.com/api/v1/mcp" {
		t.Fatalf("%+v", e)
	}
	if _, err := NewEntry("https://shop.actindo.com", "bad name"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestMergeClaude(t *testing.T) {
	doc := []byte(`{"z":1,"mcpServers":{"other":{"type":"stdio","command":"x"}},"a":[1]}`)
	got, err := MergeClaude(doc, entry(t), false)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "z": 1,
  "mcpServers": {
    "other": {
      "type": "stdio",
      "command": "x"
    },
    "actindo-shop": {
      "type": "http",
      "url": "https://shop.actindo.com/api/v1/mcp"
    }
  },
  "a": [
    1
  ]
}
`
	if string(got) != want {
		t.Fatalf("%s", got)
	}
	if _, err := MergeClaude(got, entry(t), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err %v", err)
	}
	if _, err := MergeClaude(got, entry(t), true); err != nil {
		t.Fatal(err)
	}
	if got, err := MergeClaude(nil, entry(t), false); err != nil || string(got) != ClaudeSnippet(entry(t)) {
		t.Fatalf("new file: %s %v", got, err)
	}
	if _, err := MergeClaude([]byte(`[1]`), entry(t), false); err == nil {
		t.Fatal("non-object accepted")
	}
}

func TestMergeCodexReplacesTableAndSubtables(t *testing.T) {
	doc := []byte(`model = "o"  # keep me

[mcp_servers."actindo-shop"]
url = "https://old"

[mcp_servers.actindo-shop.oauth]
client_id = "x"

[mcp_servers.keep]
url = "https://keep"
`)
	if _, err := MergeCodex(doc, entry(t), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err %v", err)
	}
	got, err := MergeCodex(doc, entry(t), true)
	if err != nil {
		t.Fatal(err)
	}
	want := `model = "o"  # keep me

[mcp_servers.keep]
url = "https://keep"

[mcp_servers.actindo-shop]
url = "https://shop.actindo.com/api/v1/mcp"
`
	if string(got) != want {
		t.Fatalf("%s", got)
	}
	if _, err := MergeCodex([]byte("[mcp_servers]\nactindo-shop = { url = \"x\" }\n"), entry(t), true); err == nil {
		t.Fatal("inline table replaced blindly")
	}
	if _, err := MergeCodex([]byte("not toml ="), entry(t), false); err == nil {
		t.Fatal("broken file accepted")
	}
}
