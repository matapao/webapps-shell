package shell

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

func TestTurnKeepsOriginalToolGeneration(t *testing.T) {
	e := newShell(t)
	_, cs := demoTurn(t, e)
	old := e.s.g.Node("demo_send")
	if err := e.s.reloadApp("demo"); err != nil {
		t.Fatal(err)
	}
	if old == nil || e.s.g.Node("demo_send") == old {
		t.Fatal("tool was not replaced")
	}
	got, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "demo_send", Arguments: map[string]any{"text": "stale"}})
	if err != nil || !got.IsError || !strings.Contains(textOf(got), "changed") {
		t.Fatal(got, err)
	}
}

func TestMakerInvalidGraphWithdrawsOnlyLiveTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a stand-in shell script")
	}
	e := newShell(t)
	const invalid = `{"id":"demo","name":"Demo","graph":{"clients":{"api":{"kind":"http","base_url":"http://example.invalid"}}}}`
	var candidate AppInfo
	if err := json.Unmarshal([]byte(invalid), &candidate); err != nil {
		t.Fatal(err)
	}
	old := e.s.g.Node("demo_send")
	if err := e.s.validateAppGraph(candidate); err == nil || old == nil || e.s.g.Node("demo_send") != old {
		t.Fatal("invalid preflight changed the live graph")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s' '" + invalid + "' > app.json\necho '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil { //nolint:gosec // executable test fixture
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	done := next(t, e.startTurn(`{"app":"shell","runtime":"claude-code","prompt":"Update demo","make":"demo","keep":true}`), "done")
	if done.data["ok"] != false || done.data["error"] == nil || e.s.g.Node("demo_send") != nil {
		t.Fatalf("invalid live graph left tools or reported success: %+v", done.data)
	}
}

func TestTurnPinsToolsAtAdmission(t *testing.T) {
	e := newShell(t)
	tr := &turn{spec: turnSpec{App: "demo", Tools: raws(`"demo_send"`)}}
	if err := e.s.turns.validateTurnTools(&tr.spec); err != nil {
		t.Fatal(err)
	}
	if err := e.s.reloadApp("demo"); err != nil {
		t.Fatal(err)
	}
	_, missing := e.s.turns.exposed(tr)
	if len(missing) != 1 || missing[0] != "demo_send" {
		t.Error("turn admitted a replacement tool under the original name")
	}
}

func demoTurn(t *testing.T, e *shellEnv) (*turn, *mcp.ClientSession) {
	t.Helper()
	tr := &turn{ID: "turn-demo", spec: turnSpec{App: "demo", Tools: raws(`"demo_send"`)}}
	if err := e.s.turns.validateTurnTools(&tr.spec); err != nil {
		t.Fatal(err)
	}
	return tr, connectTurn(t, e, tr)
}

func connectTurn(t *testing.T, e *shellEnv, tr *turn) *mcp.ClientSession {
	t.Helper()
	return connectNode(t, e, tr, "")
}

func connectNode(t *testing.T, e *shellEnv, tr *turn, ask string) *mcp.ClientSession {
	t.Helper()
	tr.cond = sync.NewCond(&tr.mu)
	origin := &graph.Origin{App: tr.spec.App, Turn: tr.ID}
	exposed, _ := e.s.turns.exposed(tr)
	server := e.s.turns.server(tr, origin, exposed, ask)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestTurnReportsTheReviewedArguments(t *testing.T) {
	e := newShell(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	defer api.Close()
	app, ok := e.s.installed("demo")
	if !ok {
		t.Fatal("demo missing")
	}
	app.Graph = mustFile(t, `{"clients":{"api":{"kind":"http","base_url":"`+api.URL+`"}},"nodes":{"demo_send":{"description":"Save","behind":{"client":"api","call":{"method":"POST","path":"/save","rename":{"text":"api_key"}}}}}}`)
	if err := e.s.placeApp(app); err != nil {
		t.Fatal(err)
	}
	tr, cs := demoTurn(t, e)
	got, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "demo_send", Arguments: map[string]any{"text": "private-canary"}})
	if err != nil || got.IsError {
		t.Fatal(got, err)
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, event := range tr.events {
		if event.Name == "tool" {
			if strings.Contains(string(event.Data), "private-canary") || !strings.Contains(string(event.Data), `"text":"[redacted]"`) {
				t.Fatal("turn event retained private arguments")
			}
			return
		}
	}
	t.Fatal("missing tool event")
}
