package graph

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

func TestMCPDiscoveryPages(t *testing.T) {
	tool := func(name string) *mcp.Tool { return &mcp.Tool{Name: name, InputSchema: obj()} }
	out, err := discoverMCP(func(cursor string) (*mcp.ListToolsResult, error) {
		switch cursor {
		case "":
			return &mcp.ListToolsResult{NextCursor: "more", Tools: []*mcp.Tool{tool("first")}}, nil
		case "more":
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{tool("last")}}, nil
		default:
			t.Fatal("unexpected cursor")
			return &mcp.ListToolsResult{}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := (&mcpConn{}).Tools(nil, out)
	if err != nil || len(list) != 2 || !strings.Contains(out.Text, "first") || !strings.Contains(out.Text, "last") {
		t.Fatal("missing page", err)
	}

	calls := 0
	out, err = discoverMCP(func(string) (*mcp.ListToolsResult, error) {
		calls++
		if calls > 2 {
			t.Fatal("repeated cursor requested again")
		}
		return &mcp.ListToolsResult{NextCursor: "again"}, nil
	})
	if err == nil || out != nil {
		t.Fatal("accepted endless empty pages")
	}
	out, err = discoverMCP(func(cursor string) (*mcp.ListToolsResult, error) {
		big := tool("large")
		big.Description = strings.Repeat("x", maxServiceResponse/2)
		next := ""
		if cursor == "" {
			next = "second"
		}
		return &mcp.ListToolsResult{Tools: []*mcp.Tool{big}, NextCursor: next}, nil
	})
	if err == nil || out != nil {
		t.Fatal("accepted oversized aggregate listing")
	}
	out, err = discoverMCP(func(string) (*mcp.ListToolsResult, error) {
		return &mcp.ListToolsResult{Meta: mcp.Meta{"large": strings.Repeat("x", maxServiceResponse)}}, nil
	})
	if err == nil || out != nil {
		t.Fatal("ignored cached metadata")
	}
}

func TestMCPBodyLimit(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.Header.Get("Accept"))
		if r.URL.Path == "/error" {
			w.WriteHeader(http.StatusBadGateway)
		}
		block := strings.Repeat("x", 32<<10)
		for range maxServiceResponse/len(block) + 1 {
			if _, err := io.WriteString(w, block); err != nil {
				return
			}
		}
	}))
	defer api.Close()
	client := &http.Client{Transport: headerTransport{origin: api.URL, base: api.Client().Transport}}
	for _, test := range []struct {
		path, media string
		limited     bool
	}{
		{"/", "application/json", true},
		{"/", "text/event-stream; charset=utf-8", false},
		{"/error", "text/event-stream", true},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, api.URL+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", test.media)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if test.limited {
			var tooLarge *http.MaxBytesError
			if !errors.As(err, &tooLarge) || n != maxServiceResponse {
				t.Fatalf("%v: %d, %v", test, n, err)
			}
		} else if err != nil || n <= maxServiceResponse {
			t.Fatalf("truncated event stream: %d, %v", n, err)
		}
	}
}
