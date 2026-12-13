package spec_test

import (
	"strings"
	"testing"

	"github.com/actindo/actindo-cli/internal/snapshot"
	"github.com/actindo/actindo-cli/internal/spec"
)

func buildAll(t *testing.T) map[string]map[string]*spec.Command {
	t.Helper()
	snap, err := snapshot.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Modules) < 20 {
		t.Fatalf("snapshot has %d modules, want the full spec", len(snap.Modules))
	}
	out := map[string]map[string]*spec.Command{}
	for _, m := range snap.Modules {
		doc, err := spec.ParseDocument(snap.Views[m.Key])
		if err != nil {
			t.Fatalf("%s: %v", m.Key, err)
		}
		cmds, err := spec.Build(m.Key, doc)
		if err != nil {
			t.Fatalf("%s: %v", m.Key, err)
		}
		byName := map[string]*spec.Command{}
		for _, c := range cmds {
			byName[c.Name()] = c
		}
		out[m.Key] = byName
	}
	return out
}

// The full spec fixture (the bundled snapshot of every module) must produce
// no two operations with one command name, and no command word that is both
// a verb and a resource.
func TestFullSpecHasNoCollisions(t *testing.T) {
	snap, err := snapshot.Load()
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, m := range snap.Modules {
		doc, err := spec.ParseDocument(snap.Views[m.Key])
		if err != nil {
			t.Fatal(err)
		}
		cmds, err := spec.Build(m.Key, doc)
		if err != nil {
			t.Fatalf("%s: %v", m.Key, err)
		}
		total += len(cmds)
		seen := map[string]bool{}
		resources := map[string]bool{}
		for _, c := range cmds {
			if seen[c.Name()] {
				t.Errorf("%s: duplicate command %q", m.Key, c.Name())
			}
			seen[c.Name()] = true
			for i := range c.Resource {
				resources[strings.Join(c.Resource[:i+1], " ")] = true
			}
			if c.Op.Method == "post" && c.Op.Deprecated && doc.HasMethod(c.Op.Path, "query") {
				t.Errorf("%s: deprecated POST twin %s became a command", m.Key, c.Op.Path)
			}
		}
		for name := range seen {
			if resources[name] {
				t.Errorf("%s: %q is both a command and a resource", m.Key, name)
			}
		}
	}
	if total < 1000 {
		t.Fatalf("only %d commands from the full spec", total)
	}
}

func TestNamingOnFullSpec(t *testing.T) {
	all := buildAll(t)
	cases := []struct {
		module, name, method, path string
	}{
		{"materials", "list", "get", "/api/v1/materials/"},
		{"materials", "get", "get", "/api/v1/materials/{sku}"},
		{"materials", "put", "put", "/api/v1/materials/{sku}"},
		{"materials", "update", "patch", "/api/v1/materials/{sku}"},
		{"materials", "delete", "delete", "/api/v1/materials/{sku}"},
		{"materials", "families archive", "post", "/api/v1/materials/families/{familyKey}/archive"},
		{"materials", "price-lists entries search", "query", "/api/v1/materials/price-lists/{priceListKey}/entries/search"},
		{"materials", "price-lists entries batch", "post", "/api/v1/materials/price-lists/{priceListKey}/entries/batch"},
		{"materials", "stock-managed activate", "post", "/api/v1/materials/{sku}/stock-managed/activate"},
		// Collisions, resolved by the fixed rule.
		{"materials", "barcodes list", "get", "/api/v1/materials/barcodes"},
		{"materials", "barcodes list-by-sku", "get", "/api/v1/materials/{sku}/barcodes"},
		{"materials", "assortments members delete", "delete", "/api/v1/materials/assortments/{assortmentKey}/members/{sku}"},
		{"materials", "assortments members delete-all", "delete", "/api/v1/materials/assortments/{assortmentKey}/members"},
		{"identity", "users sessions delete", "delete", "/api/v1/identity/users/{username}/sessions/{sessionId}"},
		{"identity", "users sessions delete-all", "delete", "/api/v1/identity/users/{username}/sessions"},
		{"billing", "payment-cases unrelated", "post", "/api/v1/billing/payment-cases/unrelated"},
		{"billing", "payment-cases unrelated-by-case-id", "post", "/api/v1/billing/payment-cases/{caseId}/unrelated"},
		// A POST on a collection creates.
		{"warehousing", "devices enrolment create", "post", "/api/v1/devices/{deviceIdentifier}/enrolment"},
		{"warehousing", "devices enrolment delete", "delete", "/api/v1/devices/{deviceIdentifier}/enrolment"},
	}
	for _, tc := range cases {
		c, ok := all[tc.module][tc.name]
		if !ok {
			t.Errorf("%s %s: no such command", tc.module, tc.name)
			continue
		}
		if c.Op.Method != tc.method || c.Op.Path != tc.path {
			t.Errorf("%s %s = %s %s, want %s %s", tc.module, tc.name, c.Op.Method, c.Op.Path, tc.method, tc.path)
		}
	}
}

const syntheticDoc = `{
  "openapi": "3.2.0",
  "info": {"title": "t", "version": "1"},
  "paths": {
    "/api/v1/shop/items": {"get": {"summary": "list"}, "post": {"summary": "create"}},
    "/api/v1/shop/items/{id}": {"get": {}, "put": {}, "patch": {}, "delete": {}},
    "/api/v1/shop/items/{id}/archive": {"post": {}},
    "/api/v1/shop/items/search": {"query": {}, "post": {"deprecated": true}},
    "/api/v1/shop/items/{id}/stock/evaluate": {"query": {}},
    "/api/v1/shop/{a}/x": {"get": {}},
    "/api/v1/shop/{b}/x": {"get": {}},
    "/api/v1/shop/{a}/y": {"get": {}},
    "/api/v1/shop/{a}/y/": {"get": {}},
    "/api/v1/shop/tags": {"post": {}},
    "/api/v1/shop/tags/{tag}": {"get": {}},
    "/api/v1/other/thing": {"get": {}},
    "/health": {"get": {}}
  }
}`

func TestNamingRules(t *testing.T) {
	doc, err := spec.ParseDocument([]byte(syntheticDoc))
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := spec.Build("shop", doc)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cmds {
		got[c.Name()] = strings.ToUpper(c.Op.Method) + " " + c.Op.Path
	}
	want := map[string]string{
		"items list":           "GET /api/v1/shop/items",
		"items create":         "POST /api/v1/shop/items",
		"items get":            "GET /api/v1/shop/items/{id}",
		"items put":            "PUT /api/v1/shop/items/{id}",
		"items update":         "PATCH /api/v1/shop/items/{id}",
		"items delete":         "DELETE /api/v1/shop/items/{id}",
		"items archive":        "POST /api/v1/shop/items/{id}/archive",
		"items search":         "QUERY /api/v1/shop/items/search",
		"items stock evaluate": "QUERY /api/v1/shop/items/{id}/stock/evaluate",
		"x list":               "GET /api/v1/shop/{a}/x",
		"x list-by-b":          "GET /api/v1/shop/{b}/x",
		"y list":               "GET /api/v1/shop/{a}/y",
		"y list-2":             "GET /api/v1/shop/{a}/y/", // indistinguishable: numeric fallback
		"tags create":          "POST /api/v1/shop/tags",
		"tags get":             "GET /api/v1/shop/tags/{tag}",
		"other thing list":     "GET /api/v1/other/thing",
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%q = %q, want %q", name, got[name], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d commands, want %d: %v", len(got), len(want), got)
	}
}

func TestNodeConflictGetsSuffix(t *testing.T) {
	doc, err := spec.ParseDocument([]byte(`{"openapi":"3.2.0","info":{"title":"t","version":"1"},"paths":{
	  "/api/v1/m/a/{id}/b": {"post": {}},
	  "/api/v1/m/a/b/{x}": {"get": {}}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := spec.Build("m", doc)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, c := range cmds {
		names[c.Name()] = true
	}
	if !names["a b-op"] || !names["a b get"] {
		t.Errorf("got %v", names)
	}
}

func TestKebab(t *testing.T) {
	for in, want := range map[string]string{
		"sessionId": "session-id", "sku": "sku", "priceListKey": "price-list-key",
		"includeCount": "include-count", "x_printing": "x-printing", "HTTPStatus": "http-status",
		"idempotency-key": "idempotency-key",
	} {
		if got := spec.Kebab(in); got != want {
			t.Errorf("Kebab(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOperationHelpers(t *testing.T) {
	doc, err := spec.ParseDocument([]byte(`{"openapi":"3.2.0","info":{"title":"t","version":"1"},
	"components":{"parameters":{"Limit":{"name":"limit","in":"query","schema":{"type":"integer"}}}},
	"paths":{"/api/v1/m/{a}/x/{b}":{
	  "parameters":[{"name":"a","in":"path","required":true}],
	  "post":{"parameters":[{"name":"b","in":"path","required":true},{"$ref":"#/components/parameters/Limit"},
	    {"name":"offset","in":"query"},{"name":"idempotency-key","in":"header","required":true}],
	    "requestBody":{"content":{"application/zip":{},"application/json":{}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ops, err := doc.Operations()
	if err != nil {
		t.Fatal(err)
	}
	op := ops[0]
	if pp := op.PathParams(); len(pp) != 2 || pp[0].Name != "a" || pp[1].Name != "b" {
		t.Errorf("path params %v", pp)
	}
	if !op.Idempotent() || !op.Pageable() {
		t.Error("want idempotent and pageable")
	}
	if ct := op.ContentTypes(); ct[0] != "application/json" {
		t.Errorf("content types %v", ct)
	}
}

func buildFrom(t *testing.T, paths string) ([]*spec.Command, error) {
	t.Helper()
	doc, err := spec.ParseDocument([]byte(`{"openapi":"3.2.0","info":{"title":"t","version":"1"},"paths":` + paths + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return spec.Build("m", doc)
}

func names(cmds []*spec.Command) map[string]string {
	out := map[string]string{}
	for _, c := range cmds {
		out[c.Name()] = strings.ToUpper(c.Op.Method) + " " + c.Op.Path
	}
	return out
}

func TestFixedCommandNames(t *testing.T) {
	// A set name replaces the derived one and is never renamed; a derived
	// name it takes yields with a numeric suffix.
	cmds, err := buildFrom(t, `{
	  "/api/v1/m/items":{"get":{},"post":{"x-actindo-command":"items list"}},
	  "/api/v1/m/items/{key}/revisions":{"get":{"x-actindo-command":"items history"}},
	  "/api/v1/m/items/{key}/barcodes":{"get":{"x-actindo-command":"Not Valid"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	got := names(cmds)
	want := map[string]string{
		"items list":          "POST /api/v1/m/items",
		"items list-2":        "GET /api/v1/m/items",
		"items history":       "GET /api/v1/m/items/{key}/revisions",
		"items barcodes list": "GET /api/v1/m/items/{key}/barcodes",
	}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for n, op := range want {
		if got[n] != op {
			t.Errorf("%q = %q, want %q (all: %v)", n, got[n], op, got)
		}
	}
	for _, c := range cmds {
		if c.Fixed != (c.Op.Command == "items list" || c.Op.Command == "items history") {
			t.Errorf("%s: fixed %v", c.Name(), c.Fixed)
		}
	}

	// A set name's words are resources: a derived verb equal to one gets -op.
	cmds, err = buildFrom(t, `{
	  "/api/v1/m/items/{key}/archive":{"post":{}},
	  "/api/v1/m/items/stats":{"get":{"x-actindo-command":"items archive count"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(cmds); got["items archive-op"] != "POST /api/v1/m/items/{key}/archive" || got["items archive count"] == "" {
		t.Fatalf("%v", got)
	}

	// Two set names alike, or a set name that is also a resource, are errors.
	if _, err := buildFrom(t, `{"/api/v1/m/a":{"get":{"x-actindo-command":"x get"}},"/api/v1/m/b":{"get":{"x-actindo-command":"x get"}}}`); err == nil {
		t.Error("duplicate set names accepted")
	}
	if _, err := buildFrom(t, `{"/api/v1/m/a":{"get":{"x-actindo-command":"items"}},"/api/v1/m/items/{k}":{"get":{}}}`); err == nil {
		t.Error("set name equal to a resource accepted")
	}
}
