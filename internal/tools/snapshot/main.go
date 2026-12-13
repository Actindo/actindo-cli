// Command snapshot refreshes the bundled offline snapshot from a coreAI
// instance:
//
//	go run ./internal/tools/snapshot -origin https://<prefix>.actindo.com
//
// The instance's address is not stored in the snapshot.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/actindo/actindo-cli/internal/snapshot"
	"github.com/actindo/actindo-cli/internal/spec"
)

func main() {
	origin := flag.String("origin", "", "instance origin, e.g. https://<prefix>.actindo.com")
	out := flag.String("out", "internal/snapshot/snapshot.json.gz", "output file")
	flag.Parse()
	if *origin == "" {
		fmt.Fprintln(os.Stderr, "snapshot: -origin is required")
		os.Exit(2)
	}
	if err := run(*origin, *out); err != nil {
		fmt.Fprintln(os.Stderr, "snapshot:", err)
		os.Exit(1)
	}
}

func run(origin, out string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	src := &spec.Source{Origin: origin, HTTP: &http.Client{Timeout: time.Minute}}
	mods, err := src.Modules(ctx)
	if err != nil {
		return err
	}
	d := &snapshot.Data{Modules: mods, Views: map[string]json.RawMessage{}}
	for _, m := range mods {
		view, err := src.View(ctx, m.Key, false)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		trimmed, err := spec.Trim(view)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		if _, err := spec.Build(m.Key, mustParse(trimmed)); err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		d.Views[m.Key] = trimmed
	}
	gz, err := snapshot.Encode(d)
	if err != nil {
		return err
	}
	//nolint:gosec // G306: a repository file
	if err := os.WriteFile(out, gz, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s: %d modules, %d bytes\n", out, len(mods), len(gz))
	return nil
}

func mustParse(b []byte) *spec.Document {
	d, err := spec.ParseDocument(b)
	if err != nil {
		panic(err)
	}
	return d
}
