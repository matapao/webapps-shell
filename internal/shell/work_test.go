package shell

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

// No runtime discovery or sign-in checks on the test computer.
func workShell(t *testing.T) *shellEnv {
	t.Helper()
	e := newShell(t)
	e.s.rtAt = time.Now().Add(time.Hour)
	e.s.rtCache = []runtimeStatus{{Runtime: "codex", Installed: true}, {Runtime: "claude-code", Installed: true, SignedIn: true}}
	return e
}

func TestWorkAdmission(t *testing.T) {
	e := workShell(t)
	// Even if a rejection regresses, this test must never start a real runtime.
	if err := os.WriteFile(filepath.Join(standIn(t), "go"), []byte("unexpected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	headers := e.as("demo", nil)
	const path = "/shell/work"
	const task = `{"description":"test"}`
	for _, method := range []string{"GET", "POST"} {
		if res, _ := e.do(method, path, task, nil); res.StatusCode != 404 {
			t.Errorf("owner %s admitted", method)
		}
		if res, _ := e.do(method, path, task, e.as("demo", map[string]string{"Origin": "https://example.invalid"})); res.StatusCode < 400 {
			t.Errorf("wrong origin %s admitted", method)
		}
	}
	if res, got := e.do("GET", path, "", headers); res.StatusCode != 200 || strings.TrimSpace(got) != `{"available":true}` {
		t.Fatalf("availability disclosed more than readiness: %s", got)
	}
	installAnother(t, e, `{"id":"other"}`)
	for _, field := range []string{
		`"app":"shell"`, `"installation":"other"`, `"make":"demo"`, `"helper":"codex"`, `"reviewNetwork":true`,
		`"runtime":"codex"`, `"model":"anything"`, `"prompt":"override"`, `"description":"override"`, `"context":null`,
		`"session":"sess-1"`, `"thread":"unowned","folder":"x"`, `"folder":"work-chat"`, `"folder":"../other"`,
		`"folder":".git"`, `"files":[{"path":"notes/.claude/settings.json"}]`,
		`"files":[{"path":"../other"}]`, `"actions":[{"name":"deploy_app"}]`, `"resources":[{"name":"demo_send","mode":"bad"}]`,
		`"route":{"entry":"x","nodes":[]}`, `"route":{"entry":"x","nodes":[{"id":"x","run":{"runtime":"codex"}}]}`,
		`"route":{"entry":"x","mostAsks":-1,"nodes":[{"id":"x"}]}`,
	} {
		if res, _ := e.do("POST", path, `{"description":"test",`+field+"}", headers); res.StatusCode != 400 {
			t.Errorf("field %s returned %d", field, res.StatusCode)
		}
	}
	if res, _ := e.do("POST", path, `{"description":"test","resources":["demo_send"]}`, e.as("other", nil)); res.StatusCode != 400 {
		t.Error("another app could use an unshared tool")
	}
	grantDemoDevice(e.s.remote)
	e.writeOnDevice("POST", path, task, true, 404)
	e.s.rtCache = []runtimeStatus{{Runtime: "claude-code", SignedIn: true}, {Runtime: "codex", Installed: true}}
	if _, got := e.do("GET", path, "", headers); strings.TrimSpace(got) != `{"available":false}` {
		t.Fatal(got)
	}
	if res, _ := e.do("POST", path, task, headers); res.StatusCode != 503 {
		t.Error("work admitted without a usable runtime")
	}
}

func (e *shellEnv) startWork(body string) <-chan sse {
	t := e.t
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", e.base+"/shell/work", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(e.s.appOrigin("demo"), "http://")
	req.Header.Set("Authorization", "Bearer "+e.s.appToken("demo"))
	req.Header.Set("Origin", e.s.appOrigin("demo"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != 200 {
		t.Fatalf("start work: %s", res.Status)
	}
	ch := make(chan sse, 64)
	go readEvents(res.Body, ch)
	return ch
}

func finishWork(t *testing.T, out string, ch <-chan sse, answer string) map[string]any {
	t.Helper()
	if err := os.WriteFile(filepath.Join(out, "go"), []byte(answer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return next(t, ch, "done").data
}

func TestWorkQuestion(t *testing.T) {
	e := workShell(t)
	out := standIn(t)
	var req workRequest
	if err := json.Unmarshal([]byte(`{"description":"review","folder":"notes","route":{"entry":"task","mostAsks":1,
		"nodes":[{"id":"task","exports":["review"]},{"id":"review","context":["role"],"answer":true}]}}`), &req); err != nil {
		t.Fatal(err)
	}
	spec, err := req.turn("demo")
	if err != nil {
		t.Fatal(err)
	}
	spec.Runtime = "claude-code"
	tr := &turn{ID: "questions", spec: spec, asks: make(chan struct{}, 1)}
	tr.cond = sync.NewCond(&tr.mu)
	ask := func() *mcp.CallToolResult {
		return e.s.turns.askNode(t.Context(), tr, &graph.Origin{App: "demo", Turn: tr.ID},
			spec.Graph.Nodes[1], map[string]any{"question": "What time?"})
	}
	// Supply a second reply so a regression cannot leave the stand-in blocked.
	for range 2 {
		if err := os.WriteFile(filepath.Join(out, "go"), []byte("At noon\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if res := ask(); res.IsError || textOf(res) != "At noon" {
		t.Fatal("first question failed", res)
	}
	args := waitFile(t, filepath.Join(out, "args"))
	dir := strings.TrimSpace(waitFile(t, filepath.Join(out, "cwd")))
	if !strings.Contains(args, "--tools\n\n") || !strings.Contains(args, "--no-session-persistence") ||
		!strings.HasPrefix(filepath.Base(dir), "webapps-shell-ask-") || e.exists("folders", "demo", "notes") {
		t.Error("answer inherited the task directory or native tools")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("question directory retained")
	}
	if res := ask(); !res.IsError {
		t.Error("a second sequential question exceeded the work request's limit")
	}
}

func TestWorkTurn(t *testing.T) {
	e := workShell(t)
	out := standIn(t)
	ch := e.startWork(`{"description":"private task","context":["private detail"],"folder":"notes","keep":true,
		"label":"A\u202etask\nprivate", "destination":"https://example.invalid/private?key=private",
		"files":[{"path":"doc/picture.png","type":"image/png"}],"actions":[{"name":"mark"}],
		"resources":[{"name":"demo_send","mode":"ask","wait":30}],"skipUnavailable":true,
		"route":{"entry":"work","mostAsks":2,"nodes":[{"id":"work","exports":["mark","review"]},
			{"id":"review","title":"Reviewer","context":["private role"],"answer":true,"exports":["demo_send"]}]}}`)
	id, _ := next(t, ch, "turn").data["turn"].(string)
	waitFile(t, filepath.Join(out, "ready"))
	if waitFile(t, filepath.Join(out, "prompt")) != "private task\n\ndoc/picture.png" || waitFile(t, filepath.Join(out, "instructions")) != "private detail" {
		t.Fatal("lost description, attachment or context")
	}
	ts := e.s.turns
	ts.mu.Lock()
	tr := ts.byID[id]
	ts.mu.Unlock()
	spec := tr.spec
	if spec.App != "demo" || spec.Runtime != "claude-code" || !spec.Keep || !spec.SkipUnavailable || spec.Folder != "notes" ||
		spec.Graph.MostAsks != 2 || spec.Graph.Nodes[1].Run == nil || spec.Graph.Nodes[1].Instructions[0] != "private role" ||
		len(spec.uses) != 1 || spec.uses[0].on || spec.uses[0].wait != 30*time.Second {
		t.Fatal("misrouted work or bypassed the gate")
	}
	if exposed, missing := ts.exposed(tr); len(missing) != 0 || !exposed["mark"] || !exposed["review"] || exposed["demo_send"] {
		t.Fatal("entry gained a nested tool")
	}
	_, owner := e.do("GET", "/shell/turns", "", nil)
	if strings.Contains(owner, "private") || !strings.Contains(owner, `"label":"Atask"`) || !strings.Contains(owner, `"destination":"https://example.invalid/…"`) {
		t.Fatalf("wrong work summary: %s", owner)
	}
	if done := finishWork(t, out, ch, "Ready"); done["ok"] != true || done["session"] != "sess-1" {
		t.Fatalf("work failed: %v", done)
	}
	if res, body := e.do("GET", "/shell/turns?turn="+id, "", e.as("demo", nil)); res.StatusCode != 200 || !strings.Contains(body, "Ready") {
		t.Fatal("app lost its own stream")
	}
	spec.Session = "sess-1"
	e.s.rtCache[0].SignedIn = true
	if ts.workRuntime(t.Context(), spec) != "claude-code" {
		t.Fatal("resumption changed providers")
	}
	spec.Folder = "other"
	if ts.workRuntime(t.Context(), spec) != "" {
		t.Fatal("a thread crossed folders")
	}
	replaceFromFile(t, e, "demo")
	spec.Folder = "notes"
	if ts.workRuntime(t.Context(), spec) != "" {
		t.Fatal("a thread crossed installations")
	}
	// Even a retained stale history record must remain inaccessible.
	ts.mu.Lock()
	ts.byID[id] = tr
	ts.order = append(ts.order, id)
	ts.mu.Unlock()
	if _, list := e.do("GET", "/shell/turns", "", nil); strings.Contains(list, id) {
		t.Fatal("stale history returned to the app list")
	}
	if res, _ := e.do("GET", "/shell/turns?turn="+id, "", e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatal("replacement read an old turn")
	}
}

func TestWorkChoice(t *testing.T) {
	const body = `{"description":"Route this","choice":{"options":[{"id":"a","title":"Notes"},{"id":"b","title":"Inbox"}]}}`
	e := workShell(t)
	out := standIn(t)
	ch := e.startWork(body)
	id, _ := next(t, ch, "turn").data["turn"].(string)
	waitFile(t, filepath.Join(out, "ready"))
	if !strings.Contains(waitFile(t, filepath.Join(out, "prompt")), "Notes") || !strings.Contains(waitFile(t, filepath.Join(out, "instructions")), "Choose") {
		t.Fatal("missing options or routing instruction")
	}
	if done := finishWork(t, out, ch, `{\"id\":\"a\",\"reason\":\"Matches\"}`); done["text"] != `{"id":"a","reason":"Matches"}` || done["ok"] != true {
		t.Fatal(done)
	}
	if _, replay := e.do("GET", "/shell/turns?turn="+id, "", e.as("demo", nil)); strings.Contains(replay, "event: activity") {
		t.Fatal("choice exposed unvalidated agent output")
	}
	var req workRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	for _, reply := range []string{`{"id":"other"}`, `{"id":"a","run":true}`, `{"id":"a","id":"b"}`, `not JSON`} {
		if _, ok := req.Choice.answer(reply); ok {
			t.Fatal("accepted a choice outside the contract")
		}
	}
	req.Actions = []funcSpec{{Name: "write"}}
	if _, err := req.turn("demo"); err == nil {
		t.Fatal("a routing choice acquired an action")
	}
}

func TestWorkChoiceStopped(t *testing.T) {
	e := workShell(t)
	out := standIn(t)
	ch := e.startWork(`{"description":"Choose","choice":{"options":[{"id":"a","title":"Notes"}]}}`)
	id := next(t, ch, "turn").data["turn"]
	waitFile(t, filepath.Join(out, "ready"))
	if res, _ := e.do("POST", "/shell/turns/stop", fmt.Sprintf(`{"turn":%q}`, id), e.as("demo", nil)); res.StatusCode != 204 {
		t.Fatal("could not stop choice")
	}
	if done := next(t, ch, "done").data; done["ok"] != false || done["text"] != "" {
		t.Fatal("stopped choice returned an unvalidated answer")
	}
}

func TestExistingWorkFolderSettings(t *testing.T) {
	e := workShell(t)
	for _, name := range []string{".git", ".claude", ".codex", ".agents", ".mcp.json"} {
		dir, err := e.s.workFolder("demo", "task"+name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.workFolder("demo", "task"+name); err == nil {
			t.Fatalf("used a task's %s", name)
		}
	}
	if err := os.Mkdir(filepath.Join(e.data, "folders", "demo", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.workFolder("demo", "other"); err == nil {
		t.Fatal("used a parent repository")
	}
	if _, err := e.s.folder("demo", "task.git", false); err != nil {
		t.Fatal("the person lost access to the folder")
	}
}

func TestWorkChatPrivate(t *testing.T) {
	e := workShell(t)
	out := standIn(t)
	const path = "/shell/turns"
	const body = `{"app":"demo","installation":"","runtime":"claude-code","folder":"work-chat","prompt":"private question","functions":[{"name":"mark"}],"keep":true}`
	headers := e.as("demo", nil)
	if res, _ := e.do("POST", path, body, headers); res.StatusCode != 404 {
		t.Fatal("app started a private work conversation")
	}
	for _, field := range []string{`"session":"other"`, `"tools":["demo_send"]`, `"graph":{}`, `"helper":"codex"`, `"reviewNetwork":true`} {
		if res, _ := e.do("POST", path, strings.TrimSuffix(body, "}")+","+field+"}", nil); res.StatusCode != 400 {
			t.Fatal("conversation acquired extra permissions", field)
		}
	}
	if res, _ := e.do("POST", path, strings.Replace(body, "mark", "permission", 1), nil); res.StatusCode != 400 {
		t.Fatal("reserved callback")
	}
	for _, bad := range []string{
		strings.Replace(body, `[{"name":"mark"}]`, "[]", 1),
		strings.Replace(body, `"installation":"",`, "", 1),
		strings.Replace(body, `"mark"`, `"mark","input":{"type":"object","properties":{"password":{"type":"string"}}}`, 1),
	} {
		if res, _ := e.do("POST", path, bad, nil); res.StatusCode != 400 {
			t.Fatal("accepted an unbound conversation or sensitive action")
		}
	}
	ch := e.startTurn(body)
	start := next(t, ch, "turn").data
	id, _ := start["turn"].(string)
	if start["callReceipts"] != true {
		t.Fatal("action receipts not advertised")
	}
	waitFile(t, filepath.Join(out, "ready"))
	args := waitFile(t, filepath.Join(out, "args"))
	if e.exists("folders", "demo", workChat) || !strings.Contains(args, "--strict-mcp-config") || !strings.Contains(args, "--tools") {
		t.Fatal("conversation used app files or personal harness configuration")
	}
	if !strings.Contains(waitFile(t, filepath.Join(out, "instructions")), "Use only the supplied app actions") {
		t.Fatal("missing work chat constraints")
	}
	var cfg struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(waitFile(t, filepath.Join(out, "mcp.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	cs := editClient(t, &mcp.StreamableClientTransport{Endpoint: cfg.MCPServers["webapps"].URL})
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "mark" {
		t.Fatalf("unexpected work tools: %v %v", list, err)
	}
	answer := make(chan *mcp.CallToolResult, 1)
	go func() {
		result, _ := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "mark", Arguments: map[string]any{"text": "private"}})
		answer <- result
	}()
	callID := next(t, ch, "call").data["id"]
	reply := fmt.Sprintf(`{"id":%q,"result":"marked"}`, callID)
	if _, got := e.do("GET", path, "", headers); strings.Contains(got, id) {
		t.Fatal("conversation visible to its app")
	}
	if res, _ := e.do("POST", path+"/answer", reply, headers); res.StatusCode != 404 {
		t.Fatal("app answered the owner's call")
	}
	if res, _ := e.do("POST", path+"/stop", fmt.Sprintf(`{"turn":%q}`, id), headers); res.StatusCode != 404 {
		t.Fatal("app stopped the owner's call")
	}
	if res, _ := e.do("POST", path+"/answer", reply, nil); res.StatusCode != 204 {
		t.Fatal("owner could not answer")
	}
	if got := <-answer; got == nil || got.IsError || textOf(got) != "marked" {
		t.Fatal("owner action reply was lost")
	}
	if receipt := next(t, ch, "call_end").data; receipt["id"] != callID || receipt["state"] != "answered" {
		t.Fatal("missing action receipt")
	}
	if done := finishWork(t, out, ch, "private answer Bearer PRIVATE"); done["session"] != nil || done["ok"] != true || done["text"] != "private answer [redacted]" {
		t.Fatal("conversation published its session or unredacted answer")
	}
	if _, replay := e.do("GET", path+"?turn="+id, "", nil); !strings.Contains(replay, `"kind":"message"`) ||
		!strings.Contains(replay, "Working on it") || strings.Contains(replay, "PRIVATE") || strings.Contains(replay, "event: activity") {
		t.Fatal("expected redacted conversation progress for the owner")
	}
	if res, _ := e.do("GET", path+"?turn="+id, "", headers); res.StatusCode != 404 {
		t.Fatal("app replayed private answers")
	}
	if _, got := e.do("GET", "/shell/activity", "", headers); strings.Contains(got, "private") || strings.Contains(got, workChat) {
		t.Fatal("app read private activity")
	}
	replaceFromFile(t, e, "demo")
	if res, _ := e.do("POST", path, body, nil); res.StatusCode != 409 {
		t.Fatalf("stale conversation returned %d", res.StatusCode)
	}
}

func TestWorkChatAction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, tr := &turns{}, progressTurn(t)
		tr.ID, tr.spec.App, tr.spec.ownerChat = "turn", "demo", true
		tr.calls = make(map[string]chan funcAnswer)
		for _, args := range []map[string]any{{"password": "PRIVATE"}, {"text": "Bearer PRIVATE"}} {
			if res := ts.function(t.Context(), tr, "mark", args, ""); !res.IsError || len(tr.events) != 0 {
				t.Fatal("private action reached the review form")
			}
		}
		tr.progress(map[string]any{"kind": "message", "text": "Bearer PRIVATE"})
		if len(tr.events) != 1 || tr.events[0].Name != "progress" || strings.Contains(string(tr.events[0].Data), "PRIVATE") {
			t.Fatal("sensitive progress reached the conversation")
		}
		for _, tc := range []struct {
			reply funcAnswer
			want  string
		}{
			{funcAnswer{Error: "PRIVATE"}, "denied"},
			{funcAnswer{Result: map[string]any{"text": "Bearer PRIVATE"}}, "denied"},
			{funcAnswer{Result: `{"rows":[{"credential":"PRIVATE"}]}`}, "denied"},
			{funcAnswer{}, "expired"}, // The virtual clock advances to the call timeout.
		} {
			done := make(chan *mcp.CallToolResult, 1)
			go func() { done <- ts.function(t.Context(), tr, "mark", map[string]any{"text": "ok"}, "") }()
			synctest.Wait()
			tr.mu.Lock()
			pending := tr.calls[fmt.Sprintf("turn-c%d", tr.nCalls)]
			tr.mu.Unlock()
			if pending == nil {
				t.Fatal("missing pending action")
			}
			if tc.want != "expired" {
				pending <- tc.reply
			}
			if res := <-done; !res.IsError || strings.Contains(textOf(res), "PRIVATE") {
				t.Fatal("unsafe action result reached the agent")
			}
			last := tr.events[len(tr.events)-1]
			if len(tr.calls) != 0 || last.Name != "call_end" || !strings.Contains(string(last.Data), `"state":"`+tc.want+`"`) {
				t.Fatal("wrong action receipt")
			}
		}
	})
}
