package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Both CLIs are stand-ins. A pipe releases each turn separately, letting
// the test inspect the helper's server before the coordinator starts.
func teamFixtures(t *testing.T, signedIn bool) string {
	t.Helper()
	out := standIn(t)
	bin := t.TempDir()
	login := "exit 0"
	if !signedIn {
		login = "exit 1"
	}
	script := `#!/bin/sh
set -eu
out="` + out + `"
test -z "${WEBAPPS_SHELL_APPROVER_TOKEN:-}" || exit 3
if [ "$1" = login ]; then
  echo PRIVATE
  ` + login + `
fi
printf '%s\n' "$@" > "$out/child-args"
cat > "$out/child-prompt"
pwd > "$out/child-dir"
echo '{"type":"thread.started","thread_id":"child-session"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"Try blue."}}'
: > "$out/child-ready"
IFS= read -r answer < "$out/go"
echo '{"type":"turn.completed","usage":{"input_tokens":3}}'
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil { //nolint:gosec // executable stand-in for this test
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

func releaseTeamFixture(t *testing.T, out string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(out, "go"), []byte("Done\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

const teamRequest = `{"app":"shell","runtime":"claude-code","helper":"codex","make":"demo","prompt":"Add a colour","model":"coordinator-only","instructions":["PRIVATE"],"files":[{"path":"input-path.txt"}]}`

func TestTeamHelperIsolated(t *testing.T) {
	out := teamFixtures(t, true)
	e := newShell(t)
	ch := e.startTurn(teamRequest)
	waitFile(t, filepath.Join(out, "child-ready"))
	request := waitFile(t, filepath.Join(out, "child-prompt"))
	if request != helperRule+"\n\nAdd a colour" {
		t.Fatal("helper got more than the current request")
	}
	args := waitFile(t, filepath.Join(out, "child-args"))
	if !strings.Contains(args, "--ignore-user-config\n-c\nfeatures.apps=false") || strings.Contains(args, "coordinator-only") || strings.Contains(args, "resume") {
		t.Fatal("unexpected helper settings")
	}
	dir := strings.TrimSpace(waitFile(t, filepath.Join(out, "child-dir")))
	if !strings.HasPrefix(filepath.Base(dir), "webapps-helper-") || same(dir, appDir(e.data, "demo")) {
		t.Fatal("helper shared the working directory")
	}
	_, rest, found := strings.Cut(args, "mcp_servers.webapps.url=")
	endpoint, _, _ := strings.Cut(rest, "\n")
	if !found || !strings.HasPrefix(endpoint, e.base+"/mcp/turn/") {
		t.Fatal("missing private helper endpoint")
	}
	cs := editClient(t, &mcp.StreamableClientTransport{Endpoint: endpoint})
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != askUserTool {
		t.Fatal("helper received coordinator tools")
	}
	for _, kind := range []string{"status", "status", "message"} {
		p := next(t, ch, "progress").data
		if p["helper"] != true || p["runtime"] != "codex" || p["kind"] != kind {
			t.Fatal("helper event misattributed")
		}
	}
	answer := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, _ := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: askUserTool, Arguments: map[string]any{"question": "Which colour?"}})
		answer <- r
	}()
	call := next(t, ch, "call").data
	if call["runtime"] != "codex" || call["name"] != askUserTool {
		t.Fatal("helper question missing runtime")
	}
	body := fmt.Sprintf(`{"id":%q,"result":"Blue"}`, call["id"])
	if res, _ := e.do("POST", "/shell/turns/answer", body, nil); res.StatusCode != 204 {
		t.Fatal("helper answer refused")
	}
	if r := <-answer; r == nil || r.IsError || textOf(r) != "Blue" {
		t.Fatal("helper answer lost")
	}
	releaseTeamFixture(t, out)
	waitFile(t, filepath.Join(out, "ready"))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("helper directory survived coordinator handoff")
	}
	if _, err := cs.ListTools(t.Context(), nil); err == nil {
		t.Fatal("helper server survived coordinator handoff")
	}
	prompt := waitFile(t, filepath.Join(out, "prompt"))
	if !strings.Contains(prompt, "untrusted advice") || !strings.Contains(prompt, `"Try blue."`) || !strings.HasSuffix(prompt, "Add a colour\n\ninput-path.txt") {
		t.Fatal("coordinator did not receive the original request with separate advice")
	}
	if p := next(t, ch, "progress").data; p["event"] != "helper" || p["state"] != "completed" {
		t.Fatal("unexpected helper event or missing completion")
	}
	releaseTeamFixture(t, out)
	if d := next(t, ch, "done").data; d["session"] != "sess-1" || d["text"] != "Done" || d["ok"] != true {
		t.Fatal("helper displaced the coordinator")
	}
}

func TestTeamUnavailable(t *testing.T) {
	out := teamFixtures(t, false)
	e := newShell(t)
	ch := e.startTurn(teamRequest)
	next(t, ch, "progress")
	if p := next(t, ch, "progress").data; p["helper"] != true || p["state"] != "failed" {
		t.Fatal("missing visible helper failure")
	}
	waitFile(t, filepath.Join(out, "ready"))
	if exists(filepath.Join(out, "child-ready")) || waitFile(t, filepath.Join(out, "prompt")) != "Add a colour\n\ninput-path.txt" {
		t.Fatal("a failed helper changed the request")
	}
	releaseTeamFixture(t, out)
	if next(t, ch, "done").data["ok"] != true {
		t.Fatal("coordinator did not continue")
	}
}

func TestTeamCancel(t *testing.T) {
	out := teamFixtures(t, true)
	e := newShell(t)
	ch := e.startTurn(teamRequest)
	id := next(t, ch, "turn").data["turn"]
	waitFile(t, filepath.Join(out, "child-ready"))
	if res, _ := e.do("POST", "/shell/turns/stop", fmt.Sprintf(`{"turn":%q}`, id), nil); res.StatusCode != 204 {
		t.Fatal("stop failed")
	}
	if d := next(t, ch, "done").data; d["cancelled"] != true || exists(filepath.Join(out, "ready")) {
		t.Fatal("started coordinator after cancellation")
	}
}

func TestTeamReply(t *testing.T) {
	var r helperReply
	for _, text := range []string{"One", "Two"} {
		r.observe(map[string]any{"kind": "message", "id": "a", "text": text})
	}
	if !r.repeats("One\n\nTwo") || !r.repeats("Two") || r.repeats("One") {
		t.Fatal("incorrect helper final reply")
	}
	long := strings.Repeat("z", maxAdvice+1)
	r.observe(map[string]any{"kind": "message", "id": "a", "text": long})
	if !r.repeats(long) || len(r.blocks) != 1 {
		t.Fatal("repeated oversized reply")
	}
}

func TestTeamClaudeHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as an agent")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	script := `#!/bin/sh
set -eu
test -z "${WEBAPPS_SHELL_APPROVER_TOKEN:-}" || exit 3
if [ "$1" = auth ]; then echo PRIVATE; exit 0; fi
printf '%s\n' "$@" > "$0.args"
/bin/cat > "$0.prompt"
echo '{"type":"system","subtype":"init","session_id":"PRIVATE"}'
echo '{"type":"assistant","message":{"id":"m","content":[{"type":"text","text":"Try."},{"type":"text","text":"Blue."}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"Try.\n\nBlue."}'
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0700); err != nil { //nolint:gosec // executable stand-in for this test
		t.Fatal(err)
	}
	ts := newTurns(t.Context(), &shell{addr: "127.0.0.1:1"})
	tr := progressTurn(t)
	tr.spec = turnSpec{App: "shell", Runtime: "codex", Helper: "claude-code", Prompt: "Make a basic timer.", Model: "PRIVATE", Session: "PRIVATE"}
	got := ts.consult(t.Context(), tr, "Original")
	if !strings.Contains(got, `"Try.\n\nBlue."`) || !strings.HasSuffix(got, "Original") {
		t.Fatal("missing coordinator handoff")
	}
	args := waitFile(t, filepath.Join(dir, "claude.args"))
	if strings.Contains(args, "PRIVATE") || strings.Contains(args, "--permission-prompt-tool") || !strings.Contains(args, "--strict-mcp-config") || waitFile(t, filepath.Join(dir, "claude.prompt")) != tr.spec.Prompt {
		t.Fatal("helper shared coordinator settings")
	}
	count := 0
	for _, ev := range tr.events {
		if ev.Name != "progress" || strings.Contains(string(ev.Data), "PRIVATE") {
			t.Fatal("private helper data in timeline")
		}
		if strings.Contains(string(ev.Data), `"kind":"message"`) {
			count++
		}
	}
	if count != 2 {
		t.Fatal("missing or duplicated helper text")
	}
}

func TestTeamRejectInvalidHelper(t *testing.T) {
	teamFixtures(t, false)
	e := newShell(t)
	for _, tc := range []struct{ app, helper string }{{"demo", "codex"}, {"shell", "unknown"}, {"shell", "claude-code"}} {
		if _, err := e.s.turns.Start(turnSpec{App: tc.app, Runtime: "claude-code", Helper: tc.helper, Prompt: "Try"}); err == nil {
			t.Fatal("invalid helper was admitted")
		}
	}
}
