package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/actindo/actindo-cli/internal/api"
	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/spec"
)

// reservedFlags are flag names a generated parameter flag cannot take.
var reservedFlags = map[string]bool{
	"profile": true, "json": true, "fields": true, "jq": true, "verbose": true, "help": true, "version": true,
	"data": true, "content-type": true, "idempotency-key": true, "yes": true, "all": true,
	"describe": true, "dry-run": true,
}

// ignoredHeaders are header parameters the CLI sets itself.
var ignoredHeaders = map[string]bool{
	"authorization": true, "idempotency-key": true, "origin": true, "sec-fetch-site": true,
	"content-type": true, "accept": true, "user-agent": true,
}

// moduleCommand builds the command tree of one module from its view.
func (a *App) moduleCommand(m spec.Module, view []byte, live bool) (*cobra.Command, error) {
	key, label := m.Key, m.Name
	doc, err := spec.ParseDocument(view)
	if err != nil {
		return nil, fmt.Errorf("module %s: %w", key, err)
	}
	cmds, err := spec.Build(key, doc)
	if err != nil {
		return nil, fmt.Errorf("module %s: %w", key, err)
	}
	long := fmt.Sprintf("%s: commands for /api/v1/%s.", label, key)
	if m.Description != "" {
		long = label + "\n\n" + wrap(m.Description, 78) + "\n\n" + fmt.Sprintf("Commands for /api/v1/%s.", key)
	}
	mod := &cobra.Command{
		Use:     key,
		Short:   moduleShort(m),
		Long:    long,
		GroupID: groupModules,
		Args:    groupArgs,
		RunE:    showHelp,
	}
	if !live {
		mod.Long += "\n\nFrom the snapshot bundled with this version (help only): sign in to load the\ncommands of your instance."
	}
	nodes := map[string]*cobra.Command{"": mod}
	for _, c := range cmds {
		parent := mod
		for i := range c.Resource {
			path := strings.Join(c.Resource[:i+1], " ")
			n, ok := nodes[path]
			if !ok {
				n = &cobra.Command{
					Use:   c.Resource[i],
					Short: "Commands for " + strings.Join(c.Resource[:i+1], " "),
					Args:  groupArgs,
					RunE:  showHelp,
				}
				nodes[path] = n
				parent.AddCommand(n)
			}
			parent = n
		}
		parent.AddCommand(a.operationCommand(c, live))
	}
	return mod, nil
}

// groupArgs rejects an unknown subcommand of a command group.
func groupArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return errs.Usage("unknown command %q for %q; see %s --help", args[0], cmd.CommandPath(), cmd.CommandPath())
	}
	return nil
}

// showHelp is the action of a command group: it prints the group's help.
func showHelp(cmd *cobra.Command, _ []string) error { return cmd.Help() }

// opFlags binds the flags of one generated command.
type opFlags struct {
	params         map[string]spec.Parameter // flag name → query or header parameter
	data           string
	contentType    string
	idempotencyKey string
	yes            bool
	all            bool
	describe       bool
	dryRun         bool
}

func (a *App) operationCommand(c *spec.Command, live bool) *cobra.Command {
	op := c.Op
	f := &opFlags{params: map[string]spec.Parameter{}}
	args := c.Args()
	use := c.Verb
	for _, p := range args {
		use += " <" + spec.Kebab(p.Name) + ">"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: shortHelp(op),
		Long:  longHelp(c),
		Args: func(cmd *cobra.Command, got []string) error {
			if f.describe {
				return nil
			}
			if len(got) != len(args) {
				names := make([]string, len(args))
				for i, p := range args {
					names[i] = "<" + spec.Kebab(p.Name) + ">"
				}
				return errs.Usage("%s takes %d argument(s) %s, got %d", cmd.CommandPath(), len(args), strings.Join(names, " "), len(got))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, posArgs []string) error {
			if f.describe {
				return a.describe(cmd, c)
			}
			req, err := buildRequest(cmd, c, f, posArgs, a)
			if err != nil {
				return err
			}
			if f.dryRun {
				return a.printDryRun(req)
			}
			if !live {
				return errs.Auth("CLI.AUTH.NOT_SIGNED_IN",
					"commands come from the bundled snapshot and serve --help only; sign in first: actindo login https://<prefix>.actindo.com")
			}
			if op.Method == "delete" && !f.yes {
				if err := a.confirm(fmt.Sprintf("Run %s (DELETE %s)?", cmd.CommandPath(), req.Path)); err != nil {
					return err
				}
			}
			client, err := a.apiClient()
			if err != nil {
				return err
			}
			if f.all {
				return a.paginate(cmd.Context(), client, req, op)
			}
			return a.send(cmd.Context(), client, req)
		},
	}
	fl := cmd.Flags()
	fl.SortFlags = false
	for _, pf := range paramFlags(op) {
		f.params[pf.flag] = pf.param
		addParamFlag(fl, pf.flag, pf.param)
	}
	if op.RequestBody != nil || op.Method == "query" {
		req := "request body"
		if op.RequestBody != nil && op.RequestBody.Required && op.Method != "query" {
			req += " (required)"
		}
		fl.StringVarP(&f.data, "data", "d", "", req+": inline JSON, @file or - for stdin")
		if types := op.ContentTypes(); len(types) > 1 || (len(types) == 1 && types[0] != "application/json") {
			fl.StringVar(&f.contentType, "content-type", "", "media type of the body: "+strings.Join(types, ", "))
		}
	}
	if op.Idempotent() {
		fl.StringVar(&f.idempotencyKey, "idempotency-key", "", "Idempotency-Key header (default: a new UUIDv4, so a retry is safe)")
	}
	if op.Method == "delete" {
		fl.BoolVarP(&f.yes, "yes", "y", false, "confirm without asking; required when there is no terminal")
	}
	if op.Method == "get" && op.Pageable() || op.Method == "query" && c.Verb == "search" {
		fl.BoolVar(&f.all, "all", false, "fetch every page (limit 100) and print one JSON object per line (NDJSON)")
	}
	fl.BoolVar(&f.describe, "describe", false, "print the parameters and the request body schema with its example")
	fl.BoolVar(&f.dryRun, "dry-run", false, "print the request instead of sending it")
	return cmd
}

type paramFlag struct {
	param spec.Parameter
	flag  string
}

// paramFlags names the flags of an operation's query and header parameters:
// the parameter name in kebab case, prefixed with "param-" when it would
// clash with a flag of the CLI or another parameter.
func paramFlags(op *spec.Operation) []paramFlag {
	var out []paramFlag
	used := map[string]bool{}
	for _, p := range append(op.QueryParams(), op.HeaderParams()...) {
		if p.In == "header" && ignoredHeaders[strings.ToLower(p.Name)] {
			continue
		}
		name := spec.Kebab(p.Name)
		for reservedFlags[name] || used[name] {
			name = "param-" + name
		}
		used[name] = true
		out = append(out, paramFlag{param: p, flag: name})
	}
	return out
}

func addParamFlag(fl *pflag.FlagSet, name string, p spec.Parameter) {
	sch := schemaInfo(p.Schema)
	usage := firstLine(p.Description)
	if p.Required {
		usage = strings.TrimSpace("(required) " + usage)
	}
	if len(sch.enum) > 0 {
		usage = strings.TrimSpace(usage + " (one of: " + strings.Join(sch.enum, ", ") + ")")
	}
	if sch.def != "" {
		usage = strings.TrimSpace(usage + " (server default: " + sch.def + ")")
	}
	switch sch.typ {
	case "array":
		fl.StringArray(name, nil, strings.TrimSpace(usage+" (repeatable)"))
	case "boolean":
		fl.String(name, "", usage)
		fl.Lookup(name).NoOptDefVal = "true"
	default:
		fl.String(name, "", usage)
	}
}

type schemaSummary struct {
	typ  string
	enum []string
	def  string
}

func schemaInfo(raw json.RawMessage) schemaSummary {
	var s struct {
		Type    any               `json:"type"`
		Enum    []any             `json:"enum"`
		Default any               `json:"default"`
		AnyOf   []json.RawMessage `json:"anyOf"`
		Items   json.RawMessage   `json:"items"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return schemaSummary{}
	}
	out := schemaSummary{}
	switch t := s.Type.(type) {
	case string:
		out.typ = t
	case []any:
		for _, x := range t {
			if str, ok := x.(string); ok && str != "null" {
				out.typ = str
				break
			}
		}
	}
	for _, e := range s.Enum {
		out.enum = append(out.enum, fmt.Sprint(e))
	}
	for _, alt := range s.AnyOf { // TypeBox unions of literals
		sub := schemaInfo(alt)
		out.enum = append(out.enum, sub.enum...)
		if out.typ == "" {
			out.typ = sub.typ
		}
	}
	if s.Default != nil {
		b, _ := json.Marshal(s.Default)
		out.def = string(b)
	}
	return out
}

func shortHelp(op *spec.Operation) string {
	s := strings.TrimSpace(op.Summary)
	if s == "" {
		s = strings.ToUpper(op.Method) + " " + op.Path
	}
	if op.Deprecated {
		s += " (deprecated)"
	}
	return s
}

func longHelp(c *spec.Command) string {
	op := c.Op
	var b strings.Builder
	b.WriteString(shortHelp(op))
	b.WriteString("\n\n")
	if d := strings.TrimSpace(op.Description); d != "" {
		b.WriteString(d)
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Request: %s %s\n", strings.ToUpper(op.Method), op.Path)
	if args := c.Args(); len(args) > 0 {
		b.WriteString("\nArguments:\n")
		for _, p := range args {
			fmt.Fprintf(&b, "  <%s>  %s\n", spec.Kebab(p.Name), firstLine(p.Description))
		}
	}
	if s := scopeHelp(op); s != "" {
		b.WriteString("\n" + s)
	}
	switch {
	case op.Method == "delete":
		b.WriteString("\nDeletes data. Without a terminal it needs --yes.\n")
	case !op.Safe():
		b.WriteString("\nChanges data.\n")
	}
	if op.Idempotent() {
		b.WriteString("Idempotent: the CLI sends a new Idempotency-Key, so repeating a failed call is safe.\n")
	}
	if op.RequestBody != nil {
		b.WriteString("\nThe body goes in --data; see --describe for its schema and an example.\n")
	}
	return b.String()
}

// scopeHelp states the scopes the API publishes for an operation.
func scopeHelp(op *spec.Operation) string {
	var b strings.Builder
	if len(op.Scopes) > 0 {
		fmt.Fprintf(&b, "Scopes: %s\n", strings.Join(op.Scopes, ", "))
	}
	if len(op.AnyScopes) > 0 {
		fmt.Fprintf(&b, "One of the scopes: %s\n", strings.Join(op.AnyScopes, ", "))
	}
	return b.String()
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n"); i >= 0 {
		s = s[:i]
	}
	return s
}

// buildRequest turns arguments and flags into an API request.
func buildRequest(cmd *cobra.Command, c *spec.Command, f *opFlags, posArgs []string, a *App) (*api.Request, error) {
	op := c.Op
	path := op.Path
	for i, p := range c.Args() {
		path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(posArgs[i]), 1)
	}
	req := &api.Request{Method: strings.ToUpper(op.Method), Path: path, Query: url.Values{}, Header: http.Header{}}
	names := make([]string, 0, len(f.params))
	for n := range f.params {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		p := f.params[name]
		fl := cmd.Flags().Lookup(name)
		if !fl.Changed {
			if p.Required {
				return nil, errs.Usage("%s needs --%s", cmd.CommandPath(), name)
			}
			continue
		}
		var values []string
		if sa, ok := fl.Value.(pflag.SliceValue); ok {
			values = sa.GetSlice()
		} else {
			values = []string{fl.Value.String()}
		}
		for _, v := range values {
			if p.In == "header" {
				req.Header.Add(p.Name, v)
			} else {
				req.Query.Add(p.Name, v)
			}
		}
	}
	if op.RequestBody != nil || op.Method == "query" {
		body, err := readData(f.data, a)
		if err != nil {
			return nil, err
		}
		ct := f.contentType
		if ct == "" {
			if types := op.ContentTypes(); len(types) > 0 {
				ct = types[0]
			} else {
				ct = "application/json"
			}
		}
		if body == nil {
			switch {
			case op.Method == "query" && ct == "application/json":
				body = []byte("{}") // QUERY needs a body; {} means no filter
			case op.RequestBody != nil && op.RequestBody.Required:
				return nil, errs.Usage("%s needs a request body: --data '{…}', --data @file.json or --data - (stdin); see --describe", cmd.CommandPath())
			}
		}
		if body != nil {
			if ct == "application/json" && !json.Valid(body) {
				return nil, errs.Usage("--data is not valid JSON")
			}
			req.Body = body
			req.ContentType = ct
		}
	}
	if op.Idempotent() {
		key := f.idempotencyKey
		if key == "" {
			key = uuid.NewString()
		}
		req.Header.Set("Idempotency-Key", key)
		if a.verbose {
			a.infof("Idempotency-Key: %s", key)
		}
	}
	return req, nil
}
