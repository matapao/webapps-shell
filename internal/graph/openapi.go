package graph

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/matapao/webapps-shell/internal/jsonutil"
)

type oaParam struct {
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Required    bool           `json:"required"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
}

type oaOp struct {
	OperationID string    `json:"operationId"`
	Summary     string    `json:"summary"`
	Description string    `json:"description"`
	Parameters  []oaParam `json:"parameters"`
	RequestBody *struct {
		Required bool `json:"required"`
		Content  map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"responses"`
}

func fromOpenAPI(text string) ([]Discovered, error) {
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := jsonutil.Decode([]byte(text), &doc); err != nil {
		return nil, fmt.Errorf("openapi: %w (JSON documents only)", err)
	}
	// Depth alone does not bound a schema with many references to the
	// same large component. Charge its encoded size on every expansion.
	remaining := maxServiceResponse
	sizes := map[string]int{}
	var resolve func(v any, depth int) any
	resolve = func(v any, depth int) any {
		if remaining < 0 {
			return nil
		}
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok && depth < 8 {
				name := strings.TrimPrefix(r, "#/components/schemas/")
				component := doc.Components.Schemas[name]
				if sizes[name] == 0 {
					b, err := json.Marshal(component)
					if err != nil {
						remaining = -1
						return nil
					}
					sizes[name] = len(b)
				}
				remaining -= sizes[name]
				return resolve(component, depth+1)
			}
			out := map[string]any{}
			for k, e := range x {
				out[k] = resolve(e, depth)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = resolve(e, depth)
			}
			return out
		}
		return v
	}
	schema := func(s map[string]any) map[string]any {
		if s == nil {
			return nil
		}
		r, _ := resolve(s, 0).(map[string]any)
		return r
	}
	var found []Discovered
	var unsupported error
	for _, p := range slices.Sorted(maps.Keys(doc.Paths)) {
		if !strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("OpenAPI paths must be relative to the service")
		}
		var inherited []oaParam
		if raw := doc.Paths[p]["parameters"]; raw != nil && jsonutil.Decode(raw, &inherited) != nil {
			return nil, fmt.Errorf("invalid OpenAPI path parameters")
		}
		for _, method := range slices.Sorted(maps.Keys(doc.Paths[p])) {
			if remaining < 0 {
				break
			}
			m := strings.ToUpper(method)
			if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, m) {
				continue
			}
			var op oaOp
			if jsonutil.Decode(doc.Paths[p][method], &op) != nil {
				continue
			}
			id := op.OperationID
			if id == "" {
				id = strings.ToLower(m) + "_" + p
			}
			spec, in, err := op.input(m, p, inherited, schema)
			if err != nil {
				// Unsupported operations cannot safely be called. They do not
				// prevent unrelated, fully mapped operations from being used.
				unsupported = fmt.Errorf("OpenAPI operation %s: %w", id, err)
				continue
			}
			var outSchema map[string]any
			for _, code := range []string{"200", "201"} {
				if r, ok := op.Responses[code]; ok {
					if ct, ok := r.Content["application/json"]; ok {
						if s := schema(ct.Schema); s != nil && s["type"] == "object" {
							outSchema = s
						}
					}
				}
			}
			ann := map[string]any{}
			switch m {
			case "GET":
				ann["readOnlyHint"] = true
			case "DELETE":
				ann["destructiveHint"] = true
			case "PUT":
				ann["idempotentHint"] = true
			}
			desc := op.Summary
			if op.Description != "" {
				desc = strings.TrimSpace(desc + ". " + op.Description)
			}
			call, _ := json.Marshal(spec)
			found = append(found, Discovered{Name: id, Node: &Node{Description: desc, InputSchema: in, OutputSchema: outSchema,
				Annotations: ann, Behind: &Behind{Call: call}}})
		}
	}
	if remaining < 0 {
		return nil, fmt.Errorf("OpenAPI schema expansion exceeds 16 MiB")
	}
	if len(found) == 0 && unsupported != nil {
		return nil, unsupported
	}
	return found, nil
}

// input builds the public schema and its matching wire mapping together.
// A caller supplies one flat object, so a name in two locations is ambiguous.
func (op oaOp) input(method, path string, inherited []oaParam, schema func(map[string]any) map[string]any) (httpCall, map[string]any, error) {
	c := httpCall{Method: method, Path: path, Body: "none"}
	props := map[string]any{}
	type field struct{ in, name string }
	own := map[field]bool{}
	for _, p := range op.Parameters {
		own[field{p.In, p.Name}] = true
	}
	params := slices.Clone(op.Parameters)
	for _, base := range inherited {
		if !own[field{base.In, base.Name}] {
			params = append(params, base)
		}
	}
	for _, p := range params {
		if p.In != "path" && p.In != "query" {
			if p.Required || p.In == "" {
				return c, nil, fmt.Errorf("unsupported parameter")
			}
			continue
		}
		if _, exists := props[p.Name]; exists || p.Name == "" || (p.In == "path") != strings.Contains(path, "{"+p.Name+"}") {
			return c, nil, fmt.Errorf("ambiguous parameter")
		}
		s := map[string]any{}
		maps.Copy(s, schema(p.Schema))
		if p.Description != "" {
			s["description"] = p.Description
		}
		props[p.Name] = s
		if p.Required || p.In == "path" {
			c.Required = append(c.Required, p.Name)
		}
		if p.In == "query" {
			c.Query = append(c.Query, p.Name)
		}
	}
	if op.RequestBody != nil {
		ct, ok := op.RequestBody.Content["application/json"]
		bs := schema(ct.Schema)
		if !ok || bs == nil || method == "GET" {
			return c, nil, fmt.Errorf("unsupported request body")
		}
		c.BodyRequired = op.RequestBody.Required
		bp, _ := bs["properties"].(map[string]any)
		if len(bp) == 0 {
			c.Body = "value"
			bp = map[string]any{"body": bs}
			if c.BodyRequired {
				c.Required = append(c.Required, "body")
			}
		} else {
			c.Body = "fields"
			req, _ := bs["required"].([]any)
			for _, raw := range req {
				name, ok := raw.(string)
				if !ok || bp[name] == nil {
					return c, nil, fmt.Errorf("unmapped required field")
				}
				if c.BodyRequired {
					c.Required = append(c.Required, name)
				} else {
					c.RequiredIfBody = append(c.RequiredIfBody, name)
				}
			}
		}
		for k, v := range bp {
			if _, exists := props[k]; exists || strings.Contains(path, "{"+k+"}") {
				return c, nil, fmt.Errorf("ambiguous body field")
			}
			props[k] = v
		}
	}
	in := map[string]any{"type": "object", "properties": props}
	if len(c.Required) > 0 {
		in["required"] = c.Required
	}
	return c, in, nil
}
