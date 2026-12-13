package spec_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/actindo/actindo-cli/internal/spec"
)

func TestSourceRevalidatesWithETag(t *testing.T) {
	var full, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/docs/modules/materials/json" || r.URL.Query().Get("examples") != "false" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"paths":{}}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	src := &spec.Source{Origin: srv.URL, CacheDir: t.TempDir(), MaxAge: time.Minute, Now: func() time.Time { return now }}
	ctx := context.Background()
	for i := 0; i < 2; i++ { // the second call is served from the fresh cache
		if _, err := src.View(ctx, "materials", false); err != nil {
			t.Fatal(err)
		}
	}
	if full.Load() != 1 || notModified.Load() != 0 {
		t.Fatalf("full=%d notModified=%d after fresh reads", full.Load(), notModified.Load())
	}
	now = now.Add(2 * time.Minute)
	body, err := src.View(ctx, "materials", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"paths":{}}` || full.Load() != 1 || notModified.Load() != 1 {
		t.Fatalf("revalidation: body=%s full=%d notModified=%d", body, full.Load(), notModified.Load())
	}

	// Unreachable instance: the stale copy is used.
	srv.Close()
	now = now.Add(time.Hour)
	if body, err := src.View(ctx, "materials", false); err != nil || string(body) != `{"paths":{}}` {
		t.Fatalf("offline: %s %v", body, err)
	}
}

func TestSourceUnknownModule(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	src := &spec.Source{Origin: srv.URL}
	if _, err := src.View(context.Background(), "nope", false); !errors.Is(err, spec.ErrUnknownModule) {
		t.Fatalf("err = %v", err)
	}
	if _, err := src.View(context.Background(), "../etc", false); !errors.Is(err, spec.ErrUnknownModule) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseSwaggerConfig(t *testing.T) {
	mods, err := spec.ParseSwaggerConfig([]byte(`{"urls":[{"url":"/docs/json","name":"All modules"},
	  {"url":"/docs/modules/orders/json","name":"Orders"},{"url":"/docs/modules/atp/json","name":"ATP"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 2 || mods[0].Key != "atp" || mods[1].Name != "Orders" {
		t.Fatalf("%+v", mods)
	}
}

func TestTrimKeepsCommandTree(t *testing.T) {
	full := []byte(`{"openapi":"3.2.0","info":{"title":"coreAI API","version":"1"},
	 "components":{"schemas":{"X":{"type":"object"}}},
	 "paths":{"/api/v1/m/{id}":{"get":{"summary":"Get it","x-actindo-command":"fetch","x-actindo-scopes":["m.read"],
	   "x-actindo-any-scopes":["m.a","m.b"],"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string","minLength":1}}],
	   "responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/X"}}}}}}}}}`)
	trimmed, err := spec.Trim(full)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := spec.ParseDocument(trimmed)
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := spec.Build("m", doc)
	if err != nil || len(cmds) != 1 || cmds[0].Name() != "fetch" {
		t.Fatalf("%v %v", cmds, err)
	}
	op := cmds[0].Op
	if op.Summary != "Get it" || doc.Info.Title != "coreAI API" || strings.Join(op.Scopes, ",") != "m.read" ||
		strings.Join(op.AnyScopes, ",") != "m.a,m.b" {
		t.Errorf("trimmed operation %+v, title %q", op, doc.Info.Title)
	}
	if doc.Components != nil {
		t.Error("components kept")
	}
}

func TestModulesFromModuleList(t *testing.T) {
	var views atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/docs/modules":
			_, _ = w.Write([]byte(`{"modules":[
			  {"key":"orders","label":"Orders","description":" Orders. More. ","url":"/docs/modules/orders/json?examples=false","etag":"\"o1\""},
			  {"key":"../x","label":"Bad","url":"","etag":""},
			  {"key":"atp","label":"ATP","description":"","url":"/docs/modules/atp/json?examples=false","etag":"\"a1\""}]}`))
		case "/docs/modules/orders/json":
			views.Add(1)
			w.Header().Set("ETag", `"o1"`)
			_, _ = w.Write([]byte(`{"paths":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	src := &spec.Source{Origin: srv.URL, CacheDir: dir, MaxAge: time.Minute, Now: func() time.Time { return now }}
	ctx := context.Background()
	mods, err := src.Modules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 2 || mods[0].Key != "atp" || mods[1].Name != "Orders" || mods[1].Description != "Orders. More." ||
		mods[1].ViewETag != `"o1"` {
		t.Fatalf("%+v", mods)
	}
	if _, err := src.View(ctx, "orders", false); err != nil {
		t.Fatal(err)
	}
	// Stale view, but the list (read again) names its ETag: no request.
	now = now.Add(time.Hour)
	src = &spec.Source{Origin: srv.URL, CacheDir: dir, MaxAge: time.Minute, Now: func() time.Time { return now }}
	if _, err := src.Modules(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := src.View(ctx, "orders", false); err != nil {
		t.Fatal(err)
	}
	if views.Load() != 1 {
		t.Fatalf("view requested %d times", views.Load())
	}
}

func TestModulesFallBackToSwaggerConfig(t *testing.T) {
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/docs/modules":
			lists.Add(1)
			http.NotFound(w, r)
		case "/docs/swagger-config":
			_, _ = w.Write([]byte(`{"urls":[{"url":"/docs/modules/orders/json","name":"Orders"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	src := &spec.Source{Origin: srv.URL, CacheDir: t.TempDir(), MaxAge: time.Minute, Now: func() time.Time { return now }}
	for i := 0; i < 2; i++ {
		mods, err := src.Modules(context.Background())
		if err != nil || len(mods) != 1 || mods[0].Name != "Orders" || mods[0].Description != "" {
			t.Fatalf("%+v %v", mods, err)
		}
	}
	if lists.Load() != 1 {
		t.Fatalf("/docs/modules asked %d times within the max age", lists.Load())
	}
	now = now.Add(time.Hour)
	if _, err := src.Modules(context.Background()); err != nil || lists.Load() != 2 {
		t.Fatalf("stale absence not rechecked: %d %v", lists.Load(), err)
	}
	if !strings.Contains(spec.HostCacheDir("/c", srv.URL), "specs") {
		t.Fatal("cache dir")
	}
}
