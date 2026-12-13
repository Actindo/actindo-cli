// Package output prints API responses: compact JSON for machines, tables and
// indented JSON for people, with --fields and --jq applied.
package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/itchyny/gojq"

	"github.com/actindo/actindo-cli/internal/errs"
)

// Options control how a response is printed.
type Options struct {
	JSON   bool     // force compact JSON even on a terminal
	Fields []string // keep only these fields (dotted paths allowed)
	JQ     string   // jq expression
	Out    io.Writer
	Err    io.Writer
	TTY    bool // stdout is a terminal
}

// Printer prints responses.
type Printer struct {
	opts Options
	code *gojq.Code
}

// New validates the options and returns a printer.
func New(opts Options) (*Printer, error) {
	p := &Printer{opts: opts}
	if opts.JQ != "" {
		q, err := gojq.Parse(opts.JQ)
		if err != nil {
			return nil, errs.Usage("invalid --jq expression: %v", err)
		}
		code, err := gojq.Compile(q)
		if err != nil {
			return nil, errs.Usage("invalid --jq expression: %v", err)
		}
		p.code = code
	}
	for _, f := range opts.Fields {
		if f == "" || strings.HasPrefix(f, ".") || strings.HasSuffix(f, ".") {
			return nil, errs.Usage("invalid --fields entry %q", f)
		}
	}
	return p, nil
}

// ParseFields splits a --fields value.
func ParseFields(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func (p *Printer) machine() bool { return p.opts.JSON || !p.opts.TTY }

// IsJSON reports whether a content type is JSON.
func IsJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return contentType == ""
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// Print prints one response body.
func (p *Printer) Print(contentType string, body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if !IsJSON(contentType) {
		if p.code != nil || len(p.opts.Fields) > 0 {
			return errs.Usage("--jq and --fields need a JSON response; this one is %s", contentType)
		}
		_, err := p.opts.Out.Write(body)
		return err
	}
	v, err := decode(body)
	if err != nil {
		_, werr := p.opts.Out.Write(body)
		return werr
	}
	if len(p.opts.Fields) > 0 {
		v = pickAll(v, p.opts.Fields)
	}
	if p.code != nil {
		return p.runJQ(v)
	}
	if !p.machine() {
		if rows, cols, ok := table(v, p.opts.Fields); ok {
			return p.printTable(rows, cols, v)
		}
		return p.writeJSON(v, len(p.opts.Fields) == 0, body, true)
	}
	return p.writeJSON(v, len(p.opts.Fields) == 0, body, false)
}

// Item prints one item of an --all stream as a line of NDJSON (or the jq
// results for it).
func (p *Printer) Item(item any) error {
	if len(p.opts.Fields) > 0 {
		item = pick(item, p.opts.Fields)
	}
	if p.code != nil {
		return p.runJQ(item)
	}
	b, err := json.Marshal(item)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(p.opts.Out, "%s\n", b)
	return err
}

func (p *Printer) runJQ(v any) error {
	iter := p.code.Run(v)
	for {
		r, ok := iter.Next()
		if !ok {
			return nil
		}
		if err, isErr := r.(error); isErr {
			var h *gojq.HaltError
			if errors.As(err, &h) && h.Value() == nil {
				return nil
			}
			return errs.Usage("--jq: %v", err)
		}
		if s, isStr := r.(string); isStr {
			if _, err := fmt.Fprintln(p.opts.Out, s); err != nil {
				return err
			}
			continue
		}
		var b []byte
		var err error
		if p.machine() {
			b, err = gojq.Marshal(r)
		} else {
			b, err = json.MarshalIndent(r, "", "  ")
		}
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(p.opts.Out, "%s\n", b); err != nil {
			return err
		}
	}
}

// writeJSON prints v; when the body is unchanged it reformats the original
// bytes so the server's key order is kept.
func (p *Printer) writeJSON(v any, original bool, body []byte, indent bool) error {
	var buf bytes.Buffer
	var err error
	switch {
	case original && indent:
		err = json.Indent(&buf, body, "", "  ")
	case original:
		err = json.Compact(&buf, body)
	default:
		var b []byte
		if indent {
			b, err = json.MarshalIndent(v, "", "  ")
		} else {
			b, err = json.Marshal(v)
		}
		buf.Write(b)
	}
	if err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err = p.opts.Out.Write(buf.Bytes())
	return err
}

func (p *Printer) printTable(rows []map[string]any, cols []string, v any) error {
	tw := tabwriter.NewWriter(p.opts.Out, 0, 4, 2, ' ', 0)
	header := make([]string, len(cols))
	for i, c := range cols {
		header[i] = strings.ToUpper(c)
	}
	_, _ = fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = cell(lookup(r, c))
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if m, ok := v.(map[string]any); ok {
		if pg, ok := m["pagination"].(map[string]any); ok && pg["hasMore"] == true && p.opts.Err != nil {
			_, _ = fmt.Fprintf(p.opts.Err, "%d shown, more available: use --all, or --offset and --limit\n", len(rows))
		}
	}
	return nil
}

func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.ReplaceAll(x, "\n", " ")
	case json.Number:
		return x.String()
	case bool:
		return fmt.Sprint(x)
	default:
		b, _ := json.Marshal(x)
		s := string(b)
		if len(s) > 40 {
			s = s[:37] + "..."
		}
		return s
	}
}

// table recognises a list: {data:[…]} or a top-level array of objects.
func table(v any, fields []string) ([]map[string]any, []string, bool) {
	items, ok := listItems(v)
	if !ok || len(items) == 0 {
		return nil, nil, false
	}
	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, nil, false
		}
		rows = append(rows, m)
	}
	cols := fields
	if len(cols) == 0 {
		cols = defaultColumns(rows[0])
	}
	if len(cols) == 0 {
		return nil, nil, false
	}
	return rows, cols, true
}

func listItems(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case map[string]any:
		if d, ok := x["data"].([]any); ok {
			return d, true
		}
	}
	return nil, false
}

// defaultColumns picks up to six scalar fields, identifying ones first.
func defaultColumns(row map[string]any) []string {
	var keys []string
	for k, v := range row {
		switch v.(type) {
		case string, json.Number, bool:
			keys = append(keys, k)
		}
	}
	rank := func(k string) int {
		l := strings.ToLower(k)
		switch {
		case l == "id" || l == "key" || l == "sku" || strings.HasSuffix(l, "number") || strings.HasSuffix(l, "key"):
			return 0
		case l == "name" || l == "title" || l == "label" || l == "status" || l == "state":
			return 1
		case strings.HasSuffix(l, "at"):
			return 3
		default:
			return 2
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := rank(keys[i]), rank(keys[j])
		if ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
	if len(keys) > 6 {
		keys = keys[:6]
	}
	return keys
}

func decode(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// Decode parses JSON keeping numbers exact.
func Decode(body []byte) (any, error) { return decode(body) }

// pickAll applies --fields to every item of a list, or to a single object.
func pickAll(v any, fields []string) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = pick(it, fields)
		}
		return out
	case map[string]any:
		if d, ok := x["data"].([]any); ok {
			out := map[string]any{}
			for k, val := range x {
				out[k] = val
			}
			items := make([]any, len(d))
			for i, it := range d {
				items[i] = pick(it, fields)
			}
			out["data"] = items
			return out
		}
		return pick(x, fields)
	}
	return v
}

// pick keeps the given (dotted) fields of an object.
func pick(v any, fields []string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for _, f := range fields {
		val, found := lookupOK(m, f)
		if !found {
			continue
		}
		parts := strings.Split(f, ".")
		cur := out
		for _, part := range parts[:len(parts)-1] {
			next, ok := cur[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[part] = next
			}
			cur = next
		}
		cur[parts[len(parts)-1]] = val
	}
	return out
}

func lookup(m map[string]any, path string) any {
	v, _ := lookupOK(m, path)
	return v
}

func lookupOK(m map[string]any, path string) (any, bool) {
	var cur any = m
	for _, part := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = obj[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}
