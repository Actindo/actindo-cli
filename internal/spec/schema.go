package spec

import (
	"encoding/json"
	"strings"
)

// maxSchemaDepth bounds $ref expansion of recursive schemas.
const maxSchemaDepth = 12

// ResolveSchema returns the schema with every #/components/schemas/ $ref
// inlined. A reference that recurses, or one deeper than maxSchemaDepth, is
// left as {"$ref": …}.
func (d *Document) ResolveSchema(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return d.resolve(v, map[string]bool{}, 0)
}

func (d *Document) resolve(v any, active map[string]bool, depth int) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			const prefix = "#/components/schemas/"
			name := strings.TrimPrefix(ref, prefix)
			if !strings.HasPrefix(ref, prefix) || active[name] || depth >= maxSchemaDepth || d.Components == nil {
				return x
			}
			target, ok := d.Components.Schemas[name]
			if !ok {
				return x
			}
			var tv any
			if json.Unmarshal(target, &tv) != nil {
				return x
			}
			active[name] = true
			out := d.resolve(tv, active, depth+1)
			delete(active, name)
			// Keep sibling keywords such as description next to the $ref.
			if m, ok := out.(map[string]any); ok && len(x) > 1 {
				merged := map[string]any{}
				for k, val := range m {
					merged[k] = val
				}
				for k, val := range x {
					if k != "$ref" {
						merged[k] = val
					}
				}
				return merged
			}
			return out
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = d.resolve(val, active, depth)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = d.resolve(val, active, depth)
		}
		return out
	default:
		return v
	}
}

// FindOperation returns the operation for a method and path.
func (d *Document) FindOperation(method, path string) (*Operation, error) {
	ops, err := d.Operations()
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		if o.Method == method && o.Path == path {
			return o, nil
		}
	}
	return nil, nil
}
