// Package spec reads the OpenAPI views a coreAI instance serves and turns
// them into the operations the command tree is built from.
package spec

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Methods the CLI maps to commands, in the order they are listed in help.
var Methods = []string{"get", "query", "post", "put", "patch", "delete"}

// Document is the part of an OpenAPI 3.x document the CLI reads.
type Document struct {
	OpenAPI    string                                `json:"openapi"`
	Info       Info                                  `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components *Components                           `json:"components,omitempty"`
}

// Info is the OpenAPI info object.
type Info struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

// Components holds the reusable parts referenced with $ref.
type Components struct {
	Schemas       map[string]json.RawMessage `json:"schemas,omitempty"`
	Parameters    map[string]json.RawMessage `json:"parameters,omitempty"`
	RequestBodies map[string]json.RawMessage `json:"requestBodies,omitempty"`
}

// Parameter is an OpenAPI parameter.
type Parameter struct {
	Ref         string          `json:"$ref,omitempty"`
	Name        string          `json:"name"`
	In          string          `json:"in"`
	Required    bool            `json:"required,omitempty"`
	Description string          `json:"description,omitempty"`
	Deprecated  bool            `json:"deprecated,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}

// RequestBody is an OpenAPI request body.
type RequestBody struct {
	Ref         string                     `json:"$ref,omitempty"`
	Required    bool                       `json:"required,omitempty"`
	Description string                     `json:"description,omitempty"`
	Content     map[string]json.RawMessage `json:"content,omitempty"`
}

// Extensions the API sets on an operation for clients such as this CLI.
const (
	// CommandExtension names the command words below the module, replacing
	// the derived name.
	CommandExtension = "x-actindo-command"
	// ScopesExtension lists the scopes a caller must all hold.
	ScopesExtension = "x-actindo-scopes"
	// AnyScopesExtension lists scopes of which a caller must hold one, in
	// addition to ScopesExtension.
	AnyScopesExtension = "x-actindo-any-scopes"
)

type rawOperation struct {
	Summary     string       `json:"summary,omitempty"`
	Description string       `json:"description,omitempty"`
	Deprecated  bool         `json:"deprecated,omitempty"`
	Parameters  []Parameter  `json:"parameters,omitempty"`
	RequestBody *RequestBody `json:"requestBody,omitempty"`
	Command     string       `json:"x-actindo-command,omitempty"`
	Scopes      []string     `json:"x-actindo-scopes,omitempty"`
	AnyScopes   []string     `json:"x-actindo-any-scopes,omitempty"`
}

// Operation is one method on one path.
type Operation struct {
	Method      string // lower case, as in the document: get, query, post, …
	Path        string
	Summary     string
	Description string
	Deprecated  bool
	Parameters  []Parameter
	RequestBody *RequestBody
	// Command is the operation's x-actindo-command: the command words below
	// the module, set by the API in place of the derived name.
	Command string
	// Scopes are the scopes a caller must all hold (x-actindo-scopes); nil
	// when the API publishes no fixed gate for the operation.
	Scopes []string
	// AnyScopes are scopes of which a caller must also hold one
	// (x-actindo-any-scopes).
	AnyScopes []string
}

// ParseDocument decodes an OpenAPI document.
func ParseDocument(data []byte) (*Document, error) {
	var d Document
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("decode OpenAPI document: %w", err)
	}
	if d.Paths == nil {
		return nil, fmt.Errorf("decode OpenAPI document: no paths")
	}
	return &d, nil
}

// Operations returns every operation of the document, sorted by path and method.
func (d *Document) Operations() ([]*Operation, error) {
	paths := make([]string, 0, len(d.Paths))
	for p := range d.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var ops []*Operation
	for _, p := range paths {
		item := d.Paths[p]
		var shared []Parameter
		if raw, ok := item["parameters"]; ok {
			if err := json.Unmarshal(raw, &shared); err != nil {
				return nil, fmt.Errorf("%s: parameters: %w", p, err)
			}
		}
		for _, m := range Methods {
			raw, ok := item[m]
			if !ok {
				continue
			}
			var ro rawOperation
			if err := json.Unmarshal(raw, &ro); err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(m), p, err)
			}
			params, err := d.mergeParameters(shared, ro.Parameters)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(m), p, err)
			}
			body := ro.RequestBody
			if body != nil && body.Ref != "" {
				body, err = d.resolveRequestBody(body.Ref)
				if err != nil {
					return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(m), p, err)
				}
			}
			ops = append(ops, &Operation{
				Method:      m,
				Path:        p,
				Summary:     ro.Summary,
				Description: ro.Description,
				Deprecated:  ro.Deprecated,
				Parameters:  params,
				RequestBody: body,
				Command:     ro.Command,
				Scopes:      ro.Scopes,
				AnyScopes:   ro.AnyScopes,
			})
		}
	}
	return ops, nil
}

// HasMethod reports whether the path has an operation for the method.
func (d *Document) HasMethod(path, method string) bool {
	_, ok := d.Paths[path][method]
	return ok
}

func (d *Document) mergeParameters(shared, own []Parameter) ([]Parameter, error) {
	var out []Parameter
	seen := map[string]int{}
	for _, list := range [][]Parameter{shared, own} {
		for _, p := range list {
			if p.Ref != "" {
				r, err := d.resolveParameter(p.Ref)
				if err != nil {
					return nil, err
				}
				p = *r
			}
			key := p.In + ":" + strings.ToLower(p.Name)
			if i, ok := seen[key]; ok {
				out[i] = p // the operation's own parameter wins
				continue
			}
			seen[key] = len(out)
			out = append(out, p)
		}
	}
	return out, nil
}

func (d *Document) resolveParameter(ref string) (*Parameter, error) {
	const prefix = "#/components/parameters/"
	if !strings.HasPrefix(ref, prefix) || d.Components == nil {
		return nil, fmt.Errorf("unsupported parameter reference %q", ref)
	}
	raw, ok := d.Components.Parameters[strings.TrimPrefix(ref, prefix)]
	if !ok {
		return nil, fmt.Errorf("unknown parameter reference %q", ref)
	}
	var p Parameter
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (d *Document) resolveRequestBody(ref string) (*RequestBody, error) {
	const prefix = "#/components/requestBodies/"
	if !strings.HasPrefix(ref, prefix) || d.Components == nil {
		return nil, fmt.Errorf("unsupported request body reference %q", ref)
	}
	raw, ok := d.Components.RequestBodies[strings.TrimPrefix(ref, prefix)]
	if !ok {
		return nil, fmt.Errorf("unknown request body reference %q", ref)
	}
	var b RequestBody
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// PathParams returns the path parameters of the operation in path order.
func (o *Operation) PathParams() []Parameter {
	byName := map[string]Parameter{}
	for _, p := range o.Parameters {
		if p.In == "path" {
			byName[p.Name] = p
		}
	}
	var out []Parameter
	for _, seg := range strings.Split(o.Path, "/") {
		if name, ok := paramName(seg); ok {
			p, found := byName[name]
			if !found {
				p = Parameter{Name: name, In: "path", Required: true}
			}
			out = append(out, p)
		}
	}
	return out
}

// QueryParams returns the query parameters of the operation.
func (o *Operation) QueryParams() []Parameter { return o.paramsIn("query") }

// HeaderParams returns the header parameters of the operation.
func (o *Operation) HeaderParams() []Parameter { return o.paramsIn("header") }

func (o *Operation) paramsIn(in string) []Parameter {
	var out []Parameter
	for _, p := range o.Parameters {
		if p.In == in {
			out = append(out, p)
		}
	}
	return out
}

// Idempotent reports whether the operation declares an Idempotency-Key header.
func (o *Operation) Idempotent() bool {
	for _, p := range o.HeaderParams() {
		if strings.EqualFold(p.Name, "Idempotency-Key") {
			return true
		}
	}
	return false
}

// Pageable reports whether the operation takes limit and offset query parameters.
func (o *Operation) Pageable() bool {
	var limit, offset bool
	for _, p := range o.QueryParams() {
		switch p.Name {
		case "limit":
			limit = true
		case "offset":
			offset = true
		}
	}
	return limit && offset
}

// ContentTypes returns the request body media types, JSON first.
func (o *Operation) ContentTypes() []string {
	if o.RequestBody == nil {
		return nil
	}
	types := make([]string, 0, len(o.RequestBody.Content))
	for t := range o.RequestBody.Content {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool {
		ji, jj := isJSON(types[i]), isJSON(types[j])
		if ji != jj {
			return ji
		}
		return types[i] < types[j]
	})
	return types
}

func isJSON(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// Safe reports whether the method changes no state.
func (o *Operation) Safe() bool {
	return o.Method == "get" || o.Method == "query"
}

func paramName(seg string) (string, bool) {
	if len(seg) > 2 && strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
		return seg[1 : len(seg)-1], true
	}
	return "", false
}
