package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/matapao/webapps-shell/internal/graph"
)

// Count every invocation, even a sign-in probe. Neither stand-in reads
// credentials or invokes any other program.
func TestSingleRuntimePerTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stand-ins are shell scripts")
	}
	const script = `#!/bin/sh
set -eu
name=${0##*/}
echo "$name" >> "${0%/*}/starts"
case "$name" in
claude)
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Claude"}]}}'
  echo '{"type":"result","subtype":"success","result":"Claude"}' ;;
codex)
  echo '{"type":"item.completed","item":{"type":"agent_message","text":"Codex"}}'
  echo '{"type":"turn.completed"}' ;;
esac
`
	bin := t.TempDir()
	for _, name := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil { //nolint:gosec // executable test fixtures
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	e := newShell(t)
	const nodes = `"graph":{"entry":"main","nodes":[{"id":"main","exports":["review","check"]},{"id":"review","run":{"runtime":"codex"}},{"id":"check","run":{}}]}`
	for _, body := range []string{
		`{"app":"shell","prompt":"Test","runtime":"claude-code","helper":"codex"}`,
		`{"app":"shell","prompt":"Test","runtime":"codex","make":"demo","helper":"claude-code"}`,
		`{"app":"shell","prompt":"Test","runtime":"codex","Helper":null}`,
		`{"app":"demo","prompt":"Test","runtime":"claude-code",` + nodes + `}`,
	} {
		if res, _ := e.do("POST", "/shell/turns", body, nil); res.StatusCode != 400 {
			t.Fatalf("accepted a second runtime: %d", res.StatusCode)
		}
	}
	starts := filepath.Join(bin, "starts")
	if _, err := os.Stat(starts); !os.IsNotExist(err) {
		t.Fatal("a rejected turn started a runtime")
	}

	for _, tc := range []struct{ body, reply string }{
		{`{"app":"shell","prompt":"Test","runtime":"claude-code","make":"demo"}`, "Claude"},
		{`{"app":"shell","prompt":"Test","runtime":"codex","folder":"chat"}`, "Codex"},
	} {
		ch := e.startTurn(tc.body)
		if p := next(t, ch, "progress").data; p["kind"] != "message" || p["text"] != tc.reply {
			t.Fatal("wrong provider progress")
		}
		if d := next(t, ch, "done").data; d["ok"] != true || d["text"] != tc.reply {
			t.Fatal("wrong provider response")
		}
	}
	ch := e.startTurn(`{"app":"demo","prompt":"Test","runtime":"codex","session":null,` + nodes + `}`)
	if next(t, ch, "done").data["ok"] != true {
		t.Fatal("same-runtime app graph failed")
	}
	// Even if a stale node bypassed admission, dispatch is pinned to its turn.
	tr, node := progressTurn(t), askedNode(t)
	tr.ID, tr.dir, tr.asks = "test", t.TempDir(), make(chan struct{}, 1)
	tr.spec = turnSpec{App: "demo", Runtime: "claude-code"}
	node.Run.Runtime = "codex"
	reply := e.s.turns.askNode(t.Context(), tr, &graph.Origin{App: "demo", Turn: tr.ID}, node, map[string]any{"question": "Test"})
	if reply.IsError || textOf(reply) != "Claude" {
		t.Fatal("nested work changed providers")
	}
	if waitFile(t, starts) != "claude\ncodex\ncodex\nclaude\n" {
		t.Fatal("a provider other than the selected one ran, or ran more than once")
	}
}
