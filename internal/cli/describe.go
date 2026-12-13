package cli

import (
	"encoding/json"
	"strings"

	"github.com/spf13/cobra"

	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/spec"
)

type describedParam struct {
	Name        string `json:"name"`
	Flag        string `json:"flag,omitempty"`
	In          string `json:"in"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Schema      any    `json:"schema,omitempty"`
}

type describedBody struct {
	Required     bool     `json:"required,omitempty"`
	ContentTypes []string `json:"contentTypes"`
	Description  string   `json:"description,omitempty"`
	Schema       any      `json:"schema,omitempty"`
	Example      any      `json:"example,omitempty"`
}

type description struct {
	Command     string           `json:"command"`
	Method      string           `json:"method"`
	Path        string           `json:"path"`
	Summary     string           `json:"summary,omitempty"`
	ChangesData bool             `json:"changesData"`
	Idempotent  bool             `json:"idempotent,omitempty"`
	Deprecated  bool             `json:"deprecated,omitempty"`
	Scopes      []string         `json:"scopes,omitempty"`
	AnyScopes   []string         `json:"anyScopes,omitempty"`
	Arguments   []describedParam `json:"arguments,omitempty"`
	Flags       []describedParam `json:"flags,omitempty"`
	Body        *describedBody   `json:"body,omitempty"`
	Description string           `json:"description,omitempty"`
}

// describe prints the request contract of a command, read from the
// instance's view with examples.
func (a *App) describe(cmd *cobra.Command, c *spec.Command) error {
	_, p, _, err := a.profile()
	if err != nil {
		return err
	}
	if p == nil || p.Host == "" {
		return errs.Auth("CLI.AUTH.NOT_SIGNED_IN", "--describe reads the instance's API description; sign in first: actindo login https://<prefix>.actindo.com")
	}
	view, err := a.source(p.Host).View(cmd.Context(), c.Module, true)
	if err != nil {
		return errs.New(errs.ExitGeneral, "CLI.SPEC", "load the API description of %s: %v", c.Module, err)
	}
	doc, err := spec.ParseDocument(view)
	if err != nil {
		return err
	}
	op, err := doc.FindOperation(c.Op.Method, c.Op.Path)
	if err != nil {
		return err
	}
	if op == nil {
		return errs.New(errs.ExitNotFound, "CLI.SPEC", "%s %s is not in the instance's API description", strings.ToUpper(c.Op.Method), c.Op.Path)
	}
	d := description{
		Command:     "actindo " + c.FullName(),
		Method:      strings.ToUpper(op.Method),
		Path:        op.Path,
		Summary:     op.Summary,
		ChangesData: !op.Safe(),
		Idempotent:  op.Idempotent(),
		Deprecated:  op.Deprecated,
		Description: op.Description,
		Scopes:      op.Scopes,
		AnyScopes:   op.AnyScopes,
	}
	for _, prm := range op.PathParams() {
		d.Arguments = append(d.Arguments, describedParam{
			Name: prm.Name, In: "path", Required: true, Description: prm.Description, Schema: doc.ResolveSchema(prm.Schema),
		})
	}
	for _, pf := range paramFlags(op) {
		prm, name := pf.param, pf.flag
		d.Flags = append(d.Flags, describedParam{
			Name: prm.Name, Flag: "--" + name, In: prm.In, Required: prm.Required,
			Description: prm.Description, Schema: doc.ResolveSchema(prm.Schema),
		})
	}
	if rb := op.RequestBody; rb != nil {
		body := &describedBody{Required: rb.Required, ContentTypes: op.ContentTypes(), Description: rb.Description}
		if len(body.ContentTypes) > 0 {
			var media struct {
				Schema   json.RawMessage            `json:"schema"`
				Example  json.RawMessage            `json:"example"`
				Examples map[string]json.RawMessage `json:"examples"`
			}
			_ = json.Unmarshal(rb.Content[body.ContentTypes[0]], &media)
			body.Schema = doc.ResolveSchema(media.Schema)
			body.Example = pickExample(media.Example, media.Examples, body.Schema)
		}
		d.Body = body
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	pr, err := a.printer()
	if err != nil {
		return err
	}
	return pr.Print("application/json", b)
}

// pickExample returns the media example, the first named example, or the
// schema's own example.
func pickExample(example json.RawMessage, examples map[string]json.RawMessage, schema any) any {
	var v any
	if len(example) > 0 && json.Unmarshal(example, &v) == nil {
		return v
	}
	for _, raw := range examples {
		var ex struct {
			Value any `json:"value"`
		}
		if json.Unmarshal(raw, &ex) == nil && ex.Value != nil {
			return ex.Value
		}
	}
	if m, ok := schema.(map[string]any); ok {
		if ex, ok := m["example"]; ok {
			return ex
		}
		if exs, ok := m["examples"].([]any); ok && len(exs) > 0 {
			return exs[0]
		}
	}
	return nil
}
