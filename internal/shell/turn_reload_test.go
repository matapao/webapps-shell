package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

func TestTurnKeepsOriginalToolGeneration(t *testing.T) {
	e := newShell(t)
	origin := &graph.Origin{App: "demo", Turn: "turn-demo"}
	tr := &turn{ID: origin.Turn, spec: turnSpec{App: origin.App, Tools: raws(`"demo_send"`)}}
	server := e.s.turns.server(tr, origin, map[string]bool{"demo_send": true}, "")
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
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
