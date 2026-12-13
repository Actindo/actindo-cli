package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/snapshot"
	"github.com/actindo/actindo-cli/internal/spec"
)

type scopedCommand struct {
	Command   string   `json:"command"`
	Method    string   `json:"method"`
	Path      string   `json:"path"`
	Scopes    []string `json:"scopes"`
	AnyScopes []string `json:"anyScopes,omitempty"`
}

type scopesResult struct {
	// Scopes is the value for actindo login --scopes.
	Scopes []string `json:"scopes"`
	// ReadOnly means every command only reads, so a read-only login suffices.
	ReadOnly bool            `json:"readOnly"`
	Commands []scopedCommand `json:"commands"`
}

func (a *App) newScopesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "scopes <module> <resource…> <verb> [<module> <resource…> <verb>…]",
		Short: "Print the scopes commands need, for actindo login --scopes",
		Long: `Print the scopes the given commands need, comma-separated, as the value for
actindo login --scopes. Name one or more commands one after the other, each
starting with its module.

The scopes come from the API description of the active profile's instance
(x-actindo-scopes), or from the snapshot bundled with this version when not
signed in. Where a command accepts one of several scopes, the first is taken
unless another command already needs one of them; stderr says so. When every
command only reads, stderr suggests --read-only as well.

With --json (or --jq, --fields) the answer is JSON: the scopes, whether a
read-only login suffices, and each command with its scopes.`,
		Example: `  actindo scopes materials list
  actindo scopes materials get orders orders search
  actindo login https://shop.actindo.com --scopes "$(actindo scopes materials get orders orders search)"`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) < 2 {
				return errs.Usage("name at least one command, e.g. actindo scopes materials list")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cmds, live, err := a.resolveCommands(cmd.Context(), args)
			if err != nil {
				return err
			}
			res := scopesFor(cmds)
			if !live {
				a.infof("note: not signed in; the scopes come from the snapshot bundled with this version.")
			}
			for _, c := range cmds {
				if len(c.Op.Scopes) == 0 && len(c.Op.AnyScopes) == 0 {
					a.infof("note: the API publishes no fixed scope for %q: any signed-in user may call it, or it checks rights per request.", "actindo "+c.FullName())
				}
			}
			if res.ReadOnly {
				a.infof("note: these commands only read; add --read-only to the login as well.")
			}
			if a.jsonFlag || a.jqFlag != "" || a.fieldsFlag != "" {
				b, _ := json.Marshal(res)
				p, err := a.printer()
				if err != nil {
					return err
				}
				return p.Print("application/json", b)
			}
			if len(res.Scopes) > 0 {
				_, _ = fmt.Fprintln(a.Stdout, strings.Join(res.Scopes, ","))
			}
			return nil
		},
	}
}

// scopesFor collects the scopes the commands need. For a choice of scopes it
// keeps one another command already needs, or else takes the first.
func scopesFor(cmds []*spec.Command) scopesResult {
	res := scopesResult{Scopes: []string{}, ReadOnly: true, Commands: []scopedCommand{}}
	need := map[string]bool{}
	for _, c := range cmds {
		for _, s := range c.Op.Scopes {
			need[s] = true
		}
	}
	for _, c := range cmds {
		res.ReadOnly = res.ReadOnly && c.Op.Safe()
		sc := scopedCommand{
			Command: "actindo " + c.FullName(), Method: strings.ToUpper(c.Op.Method), Path: c.Op.Path,
			Scopes: c.Op.Scopes, AnyScopes: c.Op.AnyScopes,
		}
		if sc.Scopes == nil {
			sc.Scopes = []string{}
		}
		res.Commands = append(res.Commands, sc)
		if len(c.Op.AnyScopes) == 0 {
			continue
		}
		met := false
		for _, s := range c.Op.AnyScopes {
			met = met || need[s]
		}
		if !met {
			need[c.Op.AnyScopes[0]] = true
		}
	}
	for s := range need {
		res.Scopes = append(res.Scopes, s)
	}
	sort.Strings(res.Scopes)
	return res
}

// resolveCommands finds the commands named one after the other in args, each
// as <module> <resource…> <verb>. It reports whether they come from the
// instance (true) or the bundled snapshot.
func (a *App) resolveCommands(ctx context.Context, args []string) ([]*spec.Command, bool, error) {
	var origin string
	if _, p, _, err := a.profile(); err != nil {
		return nil, false, err
	} else if p != nil {
		origin = p.Host
	}
	mods, live := a.moduleList(ctx, origin)
	known := map[string]bool{}
	for _, m := range mods {
		known[m.Key] = true
	}
	trees := map[string]map[string]*spec.Command{}
	var out []*spec.Command
	for i := 0; i < len(args); {
		key := args[i]
		if !known[key] {
			return nil, false, errs.Usage("unknown module %q; actindo --help lists the modules", key)
		}
		tree, ok := trees[key]
		if !ok {
			cmds, err := a.moduleCommands(ctx, origin, key, live)
			if err != nil {
				return nil, false, err
			}
			tree = map[string]*spec.Command{}
			for _, c := range cmds {
				tree[c.Name()] = c
			}
			trees[key] = tree
		}
		var found *spec.Command
		j := i + 1
		for ; j < len(args) && found == nil; j++ {
			found = tree[strings.Join(args[i+1:j+1], " ")]
		}
		if found == nil {
			return nil, false, errs.Usage("no command %q in module %s; see actindo %s --help", strings.Join(args[i+1:], " "), key, key)
		}
		out = append(out, found)
		i = j
	}
	return out, live, nil
}

// moduleCommands builds one module's commands from the instance's view, or
// from the snapshot when live is false.
func (a *App) moduleCommands(ctx context.Context, origin, key string, live bool) ([]*spec.Command, error) {
	var view []byte
	if live && origin != "" {
		v, err := a.source(origin).View(ctx, key, false)
		if err != nil {
			return nil, errs.New(errs.ExitGeneral, "CLI.SPEC", "load the API description of %s: %v", key, err)
		}
		view = v
	} else {
		snap, err := snapshot.Load()
		if err != nil {
			return nil, err
		}
		v, ok := snap.Views[key]
		if !ok {
			return nil, errs.Usage("unknown module %q", key)
		}
		view = v
	}
	doc, err := spec.ParseDocument(view)
	if err != nil {
		return nil, fmt.Errorf("module %s: %w", key, err)
	}
	cmds, err := spec.Build(key, doc)
	if err != nil {
		return nil, fmt.Errorf("module %s: %w", key, err)
	}
	return cmds, nil
}
