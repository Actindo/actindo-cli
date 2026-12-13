// Command snapshot refreshes the bundled offline snapshot from a coreAI
// instance:
//
//	go run ./internal/tools/snapshot -origin https://<prefix>.actindo.com
//
// or from an export of the API's documents: -dir holds module-list.json (the
// answer of /docs/modules) and modules/<key>.json (each module's view without
// examples). The instance's address is not stored in the snapshot.
//
// -names writes every command as "<module> <words>\t<METHOD> <path>", sorted:
// the form of the API's command-name list, to compare the two.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/actindo/actindo-cli/internal/snapshot"
	"github.com/actindo/actindo-cli/internal/spec"
)

func main() {
	origin := flag.String("origin", "", "instance origin, e.g. https://<prefix>.actindo.com")
	dir := flag.String("dir", "", "directory with module-list.json and modules/<key>.json, instead of -origin")
	out := flag.String("out", "internal/snapshot/snapshot.json.gz", "output file")
	names := flag.String("names", "", "also write the command names to this file")
	flag.Parse()
	if (*origin == "") == (*dir == "") {
		fmt.Fprintln(os.Stderr, "snapshot: give -origin or -dir")
		os.Exit(2)
	}
	var src source
	if *dir != "" {
		src = dirSource(*dir)
	} else {
		src = &spec.Source{Origin: *origin, HTTP: &http.Client{Timeout: time.Minute}}
	}
	if err := run(src, *out, *names); err != nil {
		fmt.Fprintln(os.Stderr, "snapshot:", err)
		os.Exit(1)
	}
}

// source is where the module list and views come from.
type source interface {
	Modules(ctx context.Context) ([]spec.Module, error)
	View(ctx context.Context, module string, examples bool) ([]byte, error)
}

// dirSource reads an export of the API's documents.
type dirSource string

func (d dirSource) Modules(context.Context) ([]spec.Module, error) {
	data, err := os.ReadFile(filepath.Join(string(d), "module-list.json"))
	if err != nil {
		return nil, err
	}
	return spec.ParseModuleList(data)
}

func (d dirSource) View(_ context.Context, module string, _ bool) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), "modules", module+".json"))
}

func run(src source, out, namesFile string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	mods, err := src.Modules(ctx)
	if err != nil {
		return err
	}
	d := &snapshot.Data{Modules: mods, Views: map[string]json.RawMessage{}}
	var lines []string
	for _, m := range mods {
		view, err := src.View(ctx, m.Key, false)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		trimmed, err := spec.Trim(view)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		cmds, err := spec.Build(m.Key, mustParse(trimmed))
		if err != nil {
			return fmt.Errorf("%s: %w", m.Key, err)
		}
		for _, c := range cmds {
			lines = append(lines, c.FullName()+"\t"+strings.ToUpper(c.Op.Method)+" "+c.Op.Path)
		}
		d.Views[m.Key] = trimmed
	}
	if namesFile != "" {
		sort.Strings(lines)
		//nolint:gosec // G306: a file for comparison
		if err := os.WriteFile(namesFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			return err
		}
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
