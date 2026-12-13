// Command notice writes NOTICE: the copyright and license texts of every Go
// module compiled into the actindo binary.
//
//	go run ./internal/tools/notice          # rewrite NOTICE
//	go run ./internal/tools/notice -check   # fail if NOTICE is out of date
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const header = `actindo CLI
Copyright 2026 Actindo AG

This product is licensed under the Apache License, Version 2.0 (see LICENSE).

It includes the following third-party Go modules, compiled into the binary,
each under the license reproduced below.
`

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)(\.(md|txt))?$`)

func main() {
	check := flag.Bool("check", false, "fail if NOTICE is out of date instead of writing it")
	flag.Parse()
	want, err := build()
	if err != nil {
		fmt.Fprintln(os.Stderr, "notice:", err)
		os.Exit(1)
	}
	if *check {
		got, _ := os.ReadFile("NOTICE")
		if !bytes.Equal(got, want) {
			fmt.Fprintln(os.Stderr, "notice: NOTICE is out of date; run: go run ./internal/tools/notice")
			os.Exit(1)
		}
		return
	}
	//nolint:gosec // G306: a repository file
	if err := os.WriteFile("NOTICE", want, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "notice:", err)
		os.Exit(1)
	}
}

func build() ([]byte, error) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/actindo")
	// The binary is built for every platform: list the dependencies of each.
	seen := map[string][3]string{}
	for _, target := range [][2]string{{"linux", "amd64"}, {"darwin", "arm64"}, {"windows", "amd64"}} {
		cmd = exec.Command(cmd.Path, cmd.Args[1:]...)
		cmd.Env = append(os.Environ(), "GOOS="+target[0], "GOARCH="+target[1], "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Split(line, "\t")
			if len(f) == 3 {
				seen[f[0]] = [3]string{f[0], f[1], f[2]}
			}
		}
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b bytes.Buffer
	b.WriteString(header)
	for _, p := range paths {
		m := seen[p]
		entries, err := os.ReadDir(m[2])
		if err != nil {
			return nil, err
		}
		var files []string
		for _, e := range entries {
			if !e.IsDir() && licenseFile.MatchString(e.Name()) {
				files = append(files, e.Name())
			}
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("%s %s has no license file", m[0], m[1])
		}
		sort.Strings(files)
		// No version: an update that keeps the license leaves NOTICE unchanged.
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n", strings.Repeat("=", 78), m[0], strings.Repeat("=", 78))
		for _, name := range files {
			text, err := os.ReadFile(filepath.Join(m[2], name))
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, "\n--- %s ---\n\n%s\n", name, strings.TrimSpace(strings.ReplaceAll(string(text), "\r\n", "\n")))
		}
	}
	return b.Bytes(), nil
}
