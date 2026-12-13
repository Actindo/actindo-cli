package spec_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	full := []byte(`{"openapi":"3.2.0","info":{"title":"WMS API","version":"1"},
	 "components":{"schemas":{"X":{"type":"object"}}},
	 "paths":{"/api/v1/m/{id}":{"get":{"summary":"Get it from WMS","parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string","minLength":1}}],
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
	if err != nil || len(cmds) != 1 || cmds[0].Name() != "get" {
		t.Fatalf("%v %v", cmds, err)
	}
	if cmds[0].Op.Summary != "Get it from coreAI" || doc.Info.Title != "coreAI API" {
		t.Errorf("summary %q title %q", cmds[0].Op.Summary, doc.Info.Title)
	}
	if doc.Components != nil {
		t.Error("components kept")
	}
}
