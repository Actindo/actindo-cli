package output

import (
	"bytes"
	"strings"
	"testing"
)

func print(t *testing.T, opts Options, body string) string {
	t.Helper()
	var out, errb bytes.Buffer
	opts.Out, opts.Err = &out, &errb
	p, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Print("application/json", []byte(body)); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

const list = `{"data":[{"sku":"A","name":{"en":"a"},"qty":10000000000000001},{"sku":"B","name":{"en":"b"},"qty":2}],"pagination":{"hasMore":true}}`

func TestCompactKeepsOrderAndPrecision(t *testing.T) {
	if got := print(t, Options{}, "{ \"z\": 1,\n \"a\": 10000000000000001 }"); got != "{\"z\":1,\"a\":10000000000000001}\n" {
		t.Fatalf("%q", got)
	}
}

func TestFieldsOnListItems(t *testing.T) {
	got := print(t, Options{Fields: []string{"sku", "name.en"}}, list)
	if !strings.Contains(got, `"data":[{"name":{"en":"a"},"sku":"A"},{"name":{"en":"b"},"sku":"B"}]`) {
		t.Fatalf("%s", got)
	}
}

func TestJQ(t *testing.T) {
	if got := print(t, Options{JQ: ".data[] | .qty"}, list); got != "10000000000000001\n2\n" {
		t.Fatalf("%q", got)
	}
	if got := print(t, Options{JQ: ".data[0].sku"}, list); got != "A\n" {
		t.Fatalf("raw strings: %q", got)
	}
	if _, err := New(Options{JQ: ".["}); err == nil {
		t.Fatal("invalid jq accepted")
	}
}

func TestTableOnTerminal(t *testing.T) {
	var out, errb bytes.Buffer
	p, _ := New(Options{TTY: true, Out: &out, Err: &errb, Fields: []string{"sku", "name.en"}})
	if err := p.Print("application/json", []byte(list)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "SKU  NAME.EN\nA    a\n") || !strings.Contains(errb.String(), "more available") {
		t.Fatalf("%q %q", out.String(), errb.String())
	}
}

func TestNonJSONPassesThrough(t *testing.T) {
	var out bytes.Buffer
	p, _ := New(Options{Out: &out})
	if err := p.Print("application/pdf", []byte("%PDF")); err != nil || out.String() != "%PDF" {
		t.Fatalf("%q %v", out.String(), err)
	}
	p, _ = New(Options{Out: &out, JQ: "."})
	if err := p.Print("application/pdf", []byte("%PDF")); err == nil {
		t.Fatal("jq on PDF accepted")
	}
}

func TestItemNDJSON(t *testing.T) {
	var out bytes.Buffer
	p, _ := New(Options{Out: &out, Fields: []string{"sku"}})
	v, _ := Decode([]byte(`{"sku":"A","x":1}`))
	_ = p.Item(v)
	_ = p.Item(v)
	if out.String() != "{\"sku\":\"A\"}\n{\"sku\":\"A\"}\n" {
		t.Fatalf("%q", out.String())
	}
}
