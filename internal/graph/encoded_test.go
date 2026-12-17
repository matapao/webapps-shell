package graph

import (
	"strings"
	"testing"
)

func TestClosedHTTPFileInputs(t *testing.T) {
	g, err := Load("", []byte(`{
		"clients":{"docs":{"kind":"http","base_url":"https://files.invalid"}},
		"nodes":{"file_put":{
			"inputSchema":{"type":"object","additionalProperties":false,"required":["kind","data"],
				"properties":{"kind":{"type":"string","enum":["file"]},"content":{"type":"string","contentEncoding":"base64","minLength":1,"maxLength":8},
				"data":{"type":"object","properties":{"raw":{"type":"string","contentEncoding":"base64url","minLength":1,"maxLength":8}},
					"required":["raw"],"additionalProperties":false}}},
			"behind":{"client":"docs","call":{"method":"POST","path":"/save","body":"fields","rename":{"kind":"@type"}}}
		}}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	plan := func(args map[string]any) (*Request, error) { return g.Plan(g.Node("file_put"), args) }
	valid := func() map[string]any {
		return map[string]any{"kind": "file", "data": map[string]any{"raw": "-_8"}, "content": "+/8="}
	}
	req, err := plan(valid())
	if err != nil || req.wire["body"] != `{"@type":"file","content":"+/8=","data":{"raw":"-_8"}}` {
		t.Fatalf("valid attachment: %v, %v", req, err)
	}
	for key, values := range map[string][]any{
		"data":    {nil, "notes.md", map[string]any{}, map[string]any{"raw": "AA", "path": "notes.md"}},
		"kind":    {"folder", true},
		"file":    {"private/notes.md"},
		"raw":     {"", "private/notes.md", "+/8=", "-_9", "AAAAAAAAAAAA", 17},
		"content": {nil, 23, "", "private/notes.md", "-_8=", "+/9=", "+/8=\n", "AAAAAAAABBBB"},
	} {
		for _, value := range values {
			args := valid()
			if key == "raw" {
				args["data"] = map[string]any{"raw": value}
			} else {
				args[key] = value
			}
			if _, err := plan(args); err == nil || strings.Contains(err.Error(), "notes.md") {
				t.Errorf("unsafe %s input %v: %v", key, value, err)
			}
		}
	}
	args := valid()
	delete(args, "data")
	if _, err := plan(args); err == nil {
		t.Error("missing attachment was accepted")
	}
}
