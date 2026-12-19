package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A new profile starts with no part, and stays as the person chose. One that
// was opened before there was a choice keeps every part. A choice that can't
// be read turns no agent on.
func TestPartsByDefault(t *testing.T) {
	data := t.TempDir()
	if err := startParts(data); err != nil {
		t.Fatal(err)
	}
	if p := readParts(data); p.Creator || len(p.Agents) != 0 {
		t.Fatalf("a new profile: %+v", p)
	}
	if err := writeParts(data, parts{Creator: true, Agents: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	if err := startParts(data); err != nil {
		t.Fatal(err)
	}
	if p := readParts(data); !p.Creator || len(p.Agents) != 1 {
		t.Fatalf("the next opening changed the choice: %+v", p)
	}
	for _, name := range []string{"token", "log.jsonl"} {
		old := appFolder(t, map[string]string{name: "kept"})
		if err := startParts(old); err != nil {
			t.Fatal(err)
		}
		if p := readParts(old); !p.Creator || len(p.Agents) != 2 {
			t.Fatalf("an earlier profile with its %s: %+v", name, p)
		}
	}
	for _, kept := range []string{"", "{", `{"creator":true,"agents":"codex"}`, `{"creator":false,"agents":["other"]}`} {
		if err := os.WriteFile(filepath.Join(data, partsFile), []byte(kept), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := readParts(data); p.Creator || len(p.Agents) != 0 {
			t.Errorf("%q turned on %+v", kept, p)
		}
	}
}

// The person turns a part on and off. An app can't, and learns only of the
// agents that are on.
func TestChooseParts(t *testing.T) {
	e := workShell(t)
	app := func() map[string]string { return e.as("demo", nil) }
	runtimes := func(headers map[string]string) string {
		_, b := e.do("GET", "/shell/runtimes", "", headers)
		return b
	}
	if _, b := e.do("GET", "/shell/apps", "", nil); !strings.Contains(b, `"parts":{"creator":true,"agents":["claude-code","codex"]}`) {
		t.Fatalf("the page isn't told: %s", b)
	}
	if _, b := e.do("GET", "/shell/apps", "", app()); strings.Contains(b, `"parts"`) {
		t.Fatalf("an app is told: %s", b)
	}
	if res, _ := e.do("PUT", "/shell/parts", `{"creator":false}`, app()); res.StatusCode != 404 || !readParts(e.data).Creator {
		t.Fatalf("an app chose: %d", res.StatusCode)
	}
	for _, bad := range []string{`{"agents":{"other":true}}`, `{"agents":["codex"]}`, `[]`} {
		if res, _ := e.do("PUT", "/shell/parts", bad, nil); res.StatusCode != 400 {
			t.Errorf("%s: %d", bad, res.StatusCode)
		}
	}
	// Each change leaves the rest as it was.
	for _, step := range []struct{ change, want string }{
		{`{"creator":false}`, `{"creator":false,"agents":["claude-code","codex"]}`},
		{`{"agents":{"claude-code":false}}`, `{"creator":false,"agents":["codex"]}`},
		{`{"agents":{"codex":false}}`, `{"creator":false,"agents":[]}`},
		{`{}`, `{"creator":false,"agents":[]}`},
	} {
		if res, b := e.do("PUT", "/shell/parts", step.change, nil); res.StatusCode != 200 || strings.TrimSpace(b) != step.want {
			t.Fatalf("%s: %d %s", step.change, res.StatusCode, b)
		}
	}
	if b := runtimes(nil); strings.Count(b, `"runtime"`) != 2 || strings.Contains(b, `"on"`) {
		t.Fatalf("Settings doesn't show those that are off: %s", b)
	}
	if b := runtimes(app()); strings.TrimSpace(b) != `{"runtimes":[]}` {
		t.Fatalf("an app is told of agents that are off: %s", b)
	}
	if _, b := e.do("GET", "/shell/work", "", app()); strings.TrimSpace(b) != `{"available":false}` {
		t.Fatalf("work without an agent: %s", b)
	}
	if res, b := e.do("PUT", "/shell/parts", `{"agents":{"claude-code":true}}`, nil); res.StatusCode != 200 {
		t.Fatalf("on again: %d %s", res.StatusCode, b)
	}
	if b := runtimes(app()); !strings.Contains(b, "claude-code") || strings.Contains(b, "codex") {
		t.Fatalf("the one that is on: %s", b)
	}
	if b := runtimes(nil); strings.Count(b, `"on":true`) != 1 {
		t.Fatalf("Settings: %s", b)
	}
}

// No agent is looked for, nor started, before the person turns one on.
func TestAgentsOff(t *testing.T) {
	e := newShell(t)
	if err := writeParts(e.data, parts{}); err != nil {
		t.Fatal(err)
	}
	// Even if a refusal regresses, this test must never start a real runtime.
	if err := os.WriteFile(filepath.Join(standIn(t), "go"), []byte("unexpected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.s.agents = agentSetups{
		claudeFile: func() string { return filepath.Join(e.data, partsFile) },
		codexList:  func(context.Context) ([]byte, error) { t.Error("Codex was asked"); return nil, nil },
	}
	app := e.as("demo", nil)
	if _, b := e.do("GET", "/shell/runtimes", "", app); strings.TrimSpace(b) != `{"runtimes":[]}` {
		t.Fatalf("runtimes: %s", b)
	}
	if res, _ := e.do("POST", "/shell/work", `{"description":"test"}`, app); res.StatusCode != 503 {
		t.Fatalf("work: %d", res.StatusCode)
	}
	if e.s.rtCache != nil {
		t.Fatal("an app's request looked for the agents")
	}
	if _, b := e.do("GET", "/shell/connectors/found", "", nil); strings.TrimSpace(b) != `{"found":[]}` {
		t.Fatalf("found: %s", b)
	}
	for _, who := range []struct {
		app     string
		headers map[string]string
	}{{"demo", app}, {"shell", nil}} {
		for _, runtime := range agentNames {
			res, b := e.do("POST", "/shell/turns", `{"app":"`+who.app+`","runtime":"`+runtime+`","prompt":"test"}`, who.headers)
			if res.StatusCode != 400 || !strings.Contains(b, "is off in WebApps") {
				t.Errorf("%s started %s: %d %s", who.app, runtime, res.StatusCode, b)
			}
		}
	}
	if len(e.s.turns.byID) != 0 {
		t.Fatal("a turn was kept")
	}
}

// An agent that works is let finish or stopped first: its work never goes on unseen.
func TestAgentOffWhileItWorks(t *testing.T) {
	e := workShell(t)
	working := &turn{ID: "turn-working", spec: turnSpec{App: "demo", Runtime: "codex"}}
	e.s.turns.mu.Lock()
	e.s.turns.byID[working.ID] = working
	e.s.turns.mu.Unlock()
	if res, b := e.do("PUT", "/shell/parts", `{"creator":false,"agents":{"codex":false}}`, nil); res.StatusCode != 409 || !strings.Contains(b, "Codex is working") {
		t.Fatalf("off while it works: %d %s", res.StatusCode, b)
	}
	if p := readParts(e.data); !p.Creator || len(p.Agents) != 2 {
		t.Fatalf("a refused change was kept: %+v", p)
	}
	if res, _ := e.do("PUT", "/shell/parts", `{"agents":{"claude-code":false}}`, nil); res.StatusCode != 200 {
		t.Fatal("the other one can't be turned off")
	}
	e.s.turns.mu.Lock()
	working.mu.Lock()
	working.Ended = time.Now()
	working.mu.Unlock()
	e.s.turns.mu.Unlock()
	if res, _ := e.do("PUT", "/shell/parts", `{"agents":{"codex":false}}`, nil); res.StatusCode != 200 || len(readParts(e.data).Agents) != 0 {
		t.Fatal("it stays on after its work")
	}
}
