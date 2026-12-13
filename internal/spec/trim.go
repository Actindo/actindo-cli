package spec

import (
	"encoding/json"
	"regexp"
)

// Trim reduces an OpenAPI view to what the command tree and --help need:
// paths, methods, summaries, descriptions, parameters and request body media
// types. Response schemas and components are dropped. The bundled offline
// snapshot is stored in this form.
func Trim(data []byte) ([]byte, error) {
	doc, err := ParseDocument(data)
	if err != nil {
		return nil, err
	}
	ops, err := doc.Operations()
	if err != nil {
		return nil, err
	}
	type param struct {
		Name        string          `json:"name"`
		In          string          `json:"in"`
		Required    bool            `json:"required,omitempty"`
		Description string          `json:"description,omitempty"`
		Schema      json.RawMessage `json:"schema,omitempty"`
	}
	type body struct {
		Required    bool                       `json:"required,omitempty"`
		Description string                     `json:"description,omitempty"`
		Content     map[string]json.RawMessage `json:"content,omitempty"`
	}
	type op struct {
		Summary     string  `json:"summary,omitempty"`
		Description string  `json:"description,omitempty"`
		Deprecated  bool    `json:"deprecated,omitempty"`
		Parameters  []param `json:"parameters,omitempty"`
		RequestBody *body   `json:"requestBody,omitempty"`
	}
	out := struct {
		OpenAPI string                   `json:"openapi"`
		Info    Info                     `json:"info"`
		Paths   map[string]map[string]op `json:"paths"`
	}{OpenAPI: doc.OpenAPI, Info: Info{Title: clean(doc.Info.Title), Version: doc.Info.Version}, Paths: map[string]map[string]op{}}
	for _, o := range ops {
		t := op{Summary: clean(o.Summary), Description: clean(o.Description), Deprecated: o.Deprecated}
		for _, p := range o.Parameters {
			t.Parameters = append(t.Parameters, param{
				Name: p.Name, In: p.In, Required: p.Required,
				Description: clean(p.Description), Schema: trimSchema(p.Schema),
			})
		}
		if o.RequestBody != nil {
			b := &body{Required: o.RequestBody.Required, Description: clean(o.RequestBody.Description), Content: map[string]json.RawMessage{}}
			for ct := range o.RequestBody.Content {
				b.Content[ct] = json.RawMessage(`{}`)
			}
			t.RequestBody = b
		}
		if out.Paths[o.Path] == nil {
			out.Paths[o.Path] = map[string]op{}
		}
		out.Paths[o.Path][o.Method] = t
	}
	return json.Marshal(out)
}

// trimSchema keeps the parts of a parameter schema that shape a flag.
func trimSchema(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var s map[string]json.RawMessage
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	keep := map[string]json.RawMessage{}
	for _, k := range []string{"type", "enum", "default", "format"} {
		if v, ok := s[k]; ok {
			keep[k] = v
		}
	}
	if items, ok := s["items"]; ok {
		keep["items"] = trimSchema(items)
	}
	b, _ := json.Marshal(keep)
	return b
}

var internalName = regexp.MustCompile(`\bWMS\b`)

// clean replaces the backend's internal product name with coreAI.
func clean(s string) string { return internalName.ReplaceAllString(s, "coreAI") }
