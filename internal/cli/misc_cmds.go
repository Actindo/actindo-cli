package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/actindo/actindo-cli/internal/api"
	"github.com/actindo/actindo-cli/internal/auth"
	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/mcpconfig"
	"github.com/actindo/actindo-cli/internal/upgrade"
	"github.com/actindo/actindo-cli/internal/version"
)

func (a *App) newAPICmd() *cobra.Command {
	var data, contentType, idemKey string
	var query, headers []string
	var yes, dryRun bool
	cmd := &cobra.Command{
		Use:   "api <METHOD> <path>",
		Short: "Send any request to the coreAI API",
		Long: `Send any request to the coreAI API of the active profile, like "gh api".

The path is absolute (/api/v1/...) or relative to /api/v1/. QUERY requests
without --data send {}. DELETE needs --yes when there is no terminal.`,
		Example: `  actindo api GET /api/v1/materials/SKU-1
  actindo api QUERY materials/price-lists/EUR/entries/search -d '{"limit":5}'
  actindo api PUT /api/v1/materials/SKU-1 -d @item.json
  actindo api POST /api/v1/materials/families/F1/archive --idempotency-key "$(uuidgen)"`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 2 {
				return errs.Usage("api takes <METHOD> <path>, e.g. actindo api GET /api/v1/materials/SKU-1")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			method := strings.ToUpper(args[0])
			switch method {
			case "GET", "QUERY", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
			default:
				return errs.Usage("unsupported method %q", args[0])
			}
			u, err := url.Parse(args[1])
			if err != nil {
				return errs.Usage("invalid path %q", args[1])
			}
			if u.IsAbs() || u.Host != "" {
				return errs.Usage("give a path, not a URL: the host comes from the profile")
			}
			path := u.EscapedPath()
			if !strings.HasPrefix(path, "/") {
				path = "/api/v1/" + path
			}
			req := &api.Request{Method: method, Path: path, Query: u.Query(), Header: http.Header{}}
			for _, q := range query {
				k, v, ok := strings.Cut(q, "=")
				if !ok {
					return errs.Usage("--query wants key=value, got %q", q)
				}
				req.Query.Add(k, v)
			}
			for _, h := range headers {
				k, v, ok := strings.Cut(h, ":")
				if !ok {
					return errs.Usage("--header wants 'Name: value', got %q", h)
				}
				if strings.EqualFold(strings.TrimSpace(k), "authorization") {
					return errs.Usage("the Authorization header comes from the login")
				}
				req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
			body, err := readData(data, a)
			if err != nil {
				return err
			}
			if body == nil && method == "QUERY" {
				body = []byte("{}")
			}
			if body != nil {
				req.Body = body
				req.ContentType = contentType
				if req.ContentType == "" {
					req.ContentType = "application/json"
				}
			}
			if idemKey != "" {
				req.Header.Set("Idempotency-Key", idemKey)
			}
			if dryRun {
				return a.printDryRun(req)
			}
			if method == "DELETE" && !yes {
				if err := a.confirm(fmt.Sprintf("Send DELETE %s?", path)); err != nil {
					return err
				}
			}
			client, err := a.apiClient()
			if err != nil {
				return err
			}
			return a.send(cmd.Context(), client, req)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&data, "data", "d", "", "request body: inline, @file or - for stdin")
	f.StringVar(&contentType, "content-type", "", "media type of the body (default application/json)")
	f.StringArrayVarP(&query, "query", "q", nil, "query parameter key=value (repeatable)")
	f.StringArrayVarP(&headers, "header", "H", nil, "header 'Name: value' (repeatable)")
	f.StringVar(&idemKey, "idempotency-key", "", "Idempotency-Key header")
	f.BoolVarP(&yes, "yes", "y", false, "confirm a DELETE without asking")
	f.BoolVar(&dryRun, "dry-run", false, "print the request instead of sending it")
	return cmd
}

func (a *App) newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Set up coreAI's MCP server in Claude Code or Codex",
		Args:  groupArgs,
		RunE:  showHelp,
	}
	var client, name string
	var write, force bool
	cfg := &cobra.Command{
		Use:   "config https://<prefix>.actindo.com --client claude|codex",
		Short: "Print or write the MCP server entry of a tenant",
		Long: `Print the MCP server entry of a coreAI tenant for Claude Code or Codex.

Claude Code: the "mcpServers" entry of .mcp.json in the current directory.
Codex: the [mcp_servers.<name>] table of ~/.codex/config.toml ($CODEX_HOME).

--write merges the entry into that file. Other servers and settings stay as
they are; an entry of the same name is replaced only with --force.

Needs no "actindo login" and no network: the MCP client signs in itself
through the tenant's sign-in on first use, where the login can be
restricted.`,
		Example: `  actindo mcp config https://shop.actindo.com --client claude --write
  actindo mcp config https://shop.actindo.com --client codex --write
  actindo mcp config https://shop.actindo.com --client codex --name shop`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errs.Usage("mcp config takes the tenant host, e.g. https://<prefix>.actindo.com")
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			origin, err := auth.NormalizeOrigin(args[0])
			if err != nil {
				return err
			}
			if client != mcpconfig.Claude && client != mcpconfig.Codex {
				return errs.Usage("--client must be claude or codex")
			}
			entry, err := mcpconfig.NewEntry(origin, name)
			if err != nil {
				return err
			}
			if !write {
				snippet := mcpconfig.ClaudeSnippet(entry)
				if client == mcpconfig.Codex {
					snippet = mcpconfig.CodexSnippet(entry)
				}
				_, _ = fmt.Fprint(a.Stdout, snippet)
				a.infof("%s", mcpconfig.NextStep(client, entry))
				return nil
			}
			path := mcpconfig.ClaudePath()
			merge := mcpconfig.MergeClaude
			if client == mcpconfig.Codex {
				if path, err = mcpconfig.CodexPath(); err != nil {
					return err
				}
				merge = mcpconfig.MergeCodex
			}
			doc, err := mcpconfig.ReadFile(path)
			if err != nil {
				return err
			}
			merged, err := merge(doc, entry, force)
			if errors.Is(err, mcpconfig.ErrExists) {
				return &errs.Error{Exit: errs.ExitConflict, Problem: errs.Problem{
					Code:   "CLI.MCP.ENTRY_EXISTS",
					Detail: fmt.Sprintf("%s already has an MCP server named %q; pass --force to replace it, or --name to pick another name", path, entry.Name),
				}}
			}
			if err != nil {
				return errs.New(errs.ExitGeneral, "CLI.MCP.CONFIG", "%v", err)
			}
			if err := mcpconfig.WriteFile(path, merged); err != nil {
				return err
			}
			abs, _ := filepath.Abs(path)
			a.infof("Wrote MCP server %q (%s) to %s.\n%s", entry.Name, entry.URL, abs, mcpconfig.NextStep(client, entry))
			return nil
		},
	}
	cfg.Flags().StringVar(&client, "client", "", "claude or codex (required)")
	cfg.Flags().StringVar(&name, "name", "", "server name (default actindo-<prefix>)")
	cfg.Flags().BoolVar(&write, "write", false, "merge the entry into the client's config file")
	cfg.Flags().BoolVar(&force, "force", false, "with --write, replace an entry of the same name")
	cmd.AddCommand(cfg)
	return cmd
}

func (a *App) newUpgradeCmd() *cobra.Command {
	var pin string
	var check bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Replace this binary with the latest release",
		Long: `Download the latest release (or --version) from GitHub Releases, check its
SHA-256 checksum against the release's checksums.txt, and replace this binary
in place.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			u := upgrade.New(a.HTTP, userAgent())
			var tag string
			var err error
			if pin != "" {
				tag, err = upgrade.NormalizeTag(pin)
			} else {
				tag, err = u.Latest(ctx)
			}
			if err != nil {
				return err
			}
			current := "v" + strings.TrimPrefix(version.Version, "v")
			if check {
				_, _ = fmt.Fprintf(a.Stdout, "current %s, available %s\n", current, tag)
				return nil
			}
			if tag == current {
				a.infof("actindo %s is up to date.", current)
				return nil
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}
			bin, err := u.Download(ctx, tag)
			if err != nil {
				return err
			}
			if err := upgrade.Replace(exe, bin, u.GOOS); err != nil {
				return errs.New(errs.ExitGeneral, "CLI.UPGRADE.REPLACE", "replace %s: %v", exe, err)
			}
			a.infof("Upgraded actindo %s → %s (%s), checksum verified.", current, tag, exe)
			return nil
		},
	}
	cmd.Flags().StringVar(&pin, "version", "", "install this version instead of the latest, e.g. 1.4.0")
	cmd.Flags().BoolVar(&check, "check", false, "only print the current and the available version")
	return cmd
}

func (a *App) newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the CLI version",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			v := "actindo " + version.Version
			if version.Commit != "" {
				v += " (" + version.Commit + ")"
			}
			_, _ = fmt.Fprintln(a.Stdout, v)
		},
	}
}
