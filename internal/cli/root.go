package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"strings"

	"github.com/spf13/cobra"

	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/snapshot"
	"github.com/actindo/actindo-cli/internal/spec"
	"github.com/actindo/actindo-cli/internal/upgrade"
	"github.com/actindo/actindo-cli/internal/version"
)

const rootLong = `actindo is the command-line client for coreAI.

Every command is one API call to the coreAI instance of the active profile,
run as the signed-in user. The module commands come from the instance's own
OpenAPI description, so they always match the API version it runs:

  actindo <module> <resource> <verb> [arguments] [flags]

Get started:
  actindo login https://<prefix>.actindo.com        sign in (browser)
  actindo login https://<prefix>.actindo.com --read-only
  actindo materials --help                          commands of a module
  actindo materials get SKU-1 --describe            what a command expects
  actindo scopes materials list                     scopes for a restricted login
  actindo materials list --all --fields sku,name    every material as NDJSON
  actindo api GET /api/v1/materials/SKU-1           any request

For agents: pass --json (or pipe the output) for compact JSON, trim it with
--fields and --jq, page with --all. Errors are problem+json on stderr with
one exit code per class (see README). Nothing prompts without a terminal;
delete commands then need --yes.`

// Main runs the CLI and returns the exit code.
func Main(args []string) int {
	upgrade.CleanupOld()
	app := NewApp()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return app.Run(ctx, args)
}

// Run executes the CLI with arguments and returns the exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	root := a.newRoot()
	root.SetArgs(args)
	root.SetIn(a.Stdin)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	// Global flags must be known before the module tree is loaded.
	a.preparseGlobals(root, args)
	a.attachModules(ctx, root, args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return errs.ExitOK
	}
	err = classify(err)
	errs.Write(a.Stderr, err)
	return errs.Exit(err)
}

func (a *App) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "actindo",
		Short:         "Command-line client for coreAI",
		Long:          rootLong,
		Version:       version.Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          groupArgs,
		RunE:          showHelp,
		CompletionOptions: cobra.CompletionOptions{
			HiddenDefaultCmd: false,
		},
	}
	root.SetVersionTemplate("actindo {{.Version}}\n")
	// "help" is a coreAI module; --help stays available on every command.
	root.SetHelpCommand(&cobra.Command{Use: "no-help-command", Hidden: true})
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return errs.Usage("%v", err) })

	pf := root.PersistentFlags()
	pf.StringVar(&a.profileFlag, "profile", "", "profile to use (default: $ACTINDO_PROFILE or \"default\")")
	pf.BoolVar(&a.jsonFlag, "json", false, "print compact JSON (the default when stdout is not a terminal)")
	pf.StringVar(&a.fieldsFlag, "fields", "", "comma-separated fields to keep, e.g. sku,name,barcodes (dotted paths allowed)")
	pf.StringVar(&a.jqFlag, "jq", "", "filter the JSON output with a jq expression (built in)")
	pf.BoolVarP(&a.verbose, "verbose", "v", false, "log requests to stderr")

	root.AddGroup(&cobra.Group{ID: groupCore, Title: "Core commands:"}, &cobra.Group{ID: groupModules, Title: "Modules:"})
	for _, c := range []*cobra.Command{
		a.newLoginCmd(), a.newLogoutCmd(), a.newAuthCmd(), a.newScopesCmd(), a.newAPICmd(), a.newMCPCmd(), a.newUpgradeCmd(), a.newVersionCmd(),
	} {
		c.GroupID = groupCore
		root.AddCommand(c)
	}
	root.SetCompletionCommandGroupID(groupCore)
	return root
}

const (
	groupCore    = "core"
	groupModules = "modules"
)

// builtins are names a module cannot take.
var builtins = map[string]bool{
	"login": true, "logout": true, "auth": true, "scopes": true, "api": true, "mcp": true, "upgrade": true,
	"version": true, "completion": true, "__complete": true, "__completeNoDesc": true,
	"no-help-command": true,
}

// preparseGlobals reads --profile and friends before cobra runs, because the
// module tree depends on the profile.
func (a *App) preparseGlobals(root *cobra.Command, args []string) {
	fs := root.PersistentFlags()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return
		}
		for _, name := range []string{"profile"} {
			if arg == "--"+name && i+1 < len(args) {
				_ = fs.Set(name, args[i+1])
			} else if v, ok := strings.CutPrefix(arg, "--"+name+"="); ok {
				_ = fs.Set(name, v)
			}
		}
	}
}

// valueFlags are global flags that take a separate value.
var valueFlags = map[string]bool{"--profile": true, "--fields": true, "--jq": true}

// firstPositional returns the first argument that is not a flag: the module
// or built-in command.
func firstPositional(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case a == "__complete" || a == "__completeNoDesc":
			continue
		case valueFlags[a]:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	return ""
}

// attachModules adds the module commands. Only the module named on the
// command line is loaded in full; the others are listed for help.
func (a *App) attachModules(ctx context.Context, root *cobra.Command, args []string) {
	target := firstPositional(args)
	if builtins[target] {
		return
	}
	var origin string
	if _, p, _, err := a.profile(); err == nil && p != nil {
		origin = p.Host
	}
	mods, live := a.moduleList(ctx, origin)
	if !live {
		root.Long += "\n\nNot signed in: the modules below come from the snapshot bundled with this\n" +
			"version and serve --help only. Sign in to load the commands of your instance."
	}
	known := false
	for _, m := range mods {
		if builtins[m.Key] {
			continue
		}
		if m.Key == target {
			known = true
			continue
		}
		root.AddCommand(&cobra.Command{
			Use:                m.Key,
			Short:              moduleShort(m),
			GroupID:            groupModules,
			DisableFlagParsing: true,
			RunE:               func(*cobra.Command, []string) error { return nil },
		})
	}
	if target == "" || strings.HasPrefix(target, "-") {
		return
	}
	mod := spec.Module{Key: target, Name: target}
	for _, m := range mods {
		if m.Key == target {
			mod = m
		}
	}
	if cmd := a.loadModule(ctx, origin, mod, live, known); cmd != nil {
		root.AddCommand(cmd)
	}
}

// moduleList returns the module list of the instance, or of the snapshot
// when no instance is configured or reachable.
func (a *App) moduleList(ctx context.Context, origin string) ([]spec.Module, bool) {
	if origin != "" {
		if mods, err := a.source(origin).Modules(ctx); err == nil {
			return mods, true
		}
	}
	snap, err := snapshot.Load()
	if err != nil {
		return nil, false
	}
	return snap.Modules, false
}

// loadModule builds one module's command tree from the instance's view, or
// from the snapshot (help only).
func (a *App) loadModule(ctx context.Context, origin string, mod spec.Module, live, listed bool) *cobra.Command {
	key := mod.Key
	if origin != "" && live {
		view, err := a.source(origin).View(ctx, key, false)
		if err == nil {
			if cmd, err := a.moduleCommand(mod, view, true); err == nil {
				return cmd
			} else {
				a.infof("warning: %v", err)
			}
		} else if errors.Is(err, spec.ErrUnknownModule) {
			return nil
		}
	}
	snap, err := snapshot.Load()
	if err != nil {
		return nil
	}
	view, ok := snap.Views[key]
	if !ok {
		return nil
	}
	if mod.Description == "" {
		for _, m := range snap.Modules {
			if m.Key == key {
				mod.Description = m.Description
			}
		}
	}
	cmd, err := a.moduleCommand(mod, view, false)
	if err != nil {
		return nil
	}
	return cmd
}

// moduleShort is a module's line in the root help: its label and the first
// sentence of its description.
func moduleShort(m spec.Module) string {
	if s := firstSentence(m.Description); s != "" {
		return m.Name + " — " + s
	}
	return m.Name
}

// firstSentence returns the text up to the first full stop that ends a
// sentence.
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	for i := 0; i < len(s); i++ {
		if s[i] == '.' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\n') {
			return s[:i+1]
		}
	}
	return s
}

// wrap breaks text into lines of at most width characters.
func wrap(s string, width int) string {
	var b strings.Builder
	for i, para := range strings.Split(strings.TrimSpace(s), "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		n := 0
		for j, w := range strings.Fields(para) {
			if j > 0 && n+1+len([]rune(w)) > width {
				b.WriteByte('\n')
				n = 0
			} else if j > 0 {
				b.WriteByte(' ')
				n++
			}
			b.WriteString(w)
			n += len([]rune(w))
		}
	}
	return b.String()
}

// classify turns cobra's own errors into usage errors.
func classify(err error) error {
	var e *errs.Error
	if errors.As(err, &e) {
		return err
	}
	var je *json.SyntaxError
	if errors.As(err, &je) {
		return errs.Usage("%v", err)
	}
	msg := err.Error()
	for _, p := range []string{"unknown command", "unknown flag", "unknown shorthand", "accepts ", "requires ",
		"invalid argument", "required flag", "flag needs", "bad flag", "if any flags in the group"} {
		if strings.HasPrefix(msg, p) {
			return errs.Usage("%s", msg)
		}
	}
	if errors.Is(err, context.Canceled) {
		return &errs.Error{Exit: errs.ExitGeneral, Problem: errs.Problem{Code: "CLI.CANCELLED", Detail: "cancelled"}}
	}
	return err
}
