package graph

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func obj(props ...string) map[string]any {
	p := map[string]any{}
	for _, k := range props {
		p[k] = map[string]any{"type": "string"}
	}
	return map[string]any{"type": "object", "properties": p}
}

func must(t *testing.T, text, what string) {
	t.Helper()
	if !strings.Contains(text, what) {
		t.Fatalf("expected %q in:\n%s", what, text)
	}
}

// An agent runtime behind a node: found on PATH, given the prompt on stdin,
// in the mode and folder the approver saw. A stand-in "claude" plays it.
func TestRuntimeBehindANode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in runtime is a shell script")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"args: $*\"\necho \"cwd: $(pwd)\"\necho \"prompt: $(cat)\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil { //nolint:gosec // the stand-in harness must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	work := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"name": "rt",
		"clients": map[string]any{"agent": map[string]any{"kind": "runtime", "runtime": "claude", "cwd": work}},
		"nodes": map[string]any{"second_opinion": map[string]any{"description": "Second opinion.", "inputSchema": obj("question"),
			"behind": map[string]any{"client": "agent", "template": "Opinion on: {question}"}}}})
	g, err := Load("", raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.Plan(g.Node("second_opinion"), map[string]any{"question": "refund 49 EUR?"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != "Send for processing" || r.Payload["prompt"] != "Opinion on: refund 49 EUR?" || r.Payload["program"] != filepath.Join(dir, "claude") {
		t.Fatalf("%+v", r.Payload)
	}
	// Mutating the display copy cannot change the approved command.
	args, _ := r.Payload["args"].([]string)
	args[0] = "changed"
	out, err := r.SendContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	must(t, out.Text, "args: -p --output-format text\n")
	real, _ := filepath.EvalSymlinks(work) // on macOS the temporary folder is reached through a link
	must(t, out.Text, "cwd: "+real)
	must(t, out.Text, "prompt: Opinion on: refund 49 EUR?")
}

// A dot names an app's client: the graph file's own have none.
func TestGraphFileClientNames(t *testing.T) {
	if _, err := Load("", []byte(`{"name":"g","clients":{"corp.db":{"kind":"http","base_url":"https://db.example"}}}`)); err == nil {
		t.Fatal("a dotted client in the graph file")
	}
}
