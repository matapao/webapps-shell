package shell

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

type shellEnv struct {
	t     *testing.T
	s     *shell
	base  string
	token string
	data  string
	h     http.Handler // the shell's own handler, as Serve makes it
}

// newShell serves a shell on a data folder of its own, with one app
// installed and a REST service behind one of its nodes.
func newShell(t *testing.T) *shellEnv {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		writeJSON(w, 200, map[string]any{"path": r.URL.Path, "method": r.Method, "body": string(b)})
	}))
	t.Cleanup(api.Close)
	src := t.TempDir()
	app := map[string]any{"id": "demo", "name": "Demo", "version": "1.0.0", "icon": "icon.svg",
		"graph": map[string]any{
			"clients": map[string]any{"api": map[string]any{"kind": "http", "base_url": api.URL}},
			"nodes": map[string]any{"demo_send": map[string]any{"description": "Send something.", "inputSchema": obj("text"),
				"behind": map[string]any{"client": "api", "call": map[string]any{"method": "POST", "path": "/send"}}}},
		}}
	b, _ := json.Marshal(app)
	for name, body := range map[string]string{"app.json": string(b), "index.html": "<p>demo</p>", "icon.svg": "<svg/>"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data := t.TempDir()
	if _, err := installFolder(data, src, nil); err != nil {
		t.Fatal(err)
	}
	g, err := graph.Load("", []byte(`{"name":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	a, err := gates.NewServer(g, gates.Options{MaxChars: 20000, GraphTools: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBAPPS_SHELL_APPROVER_TOKEN", "shell-token")
	srv := httptest.NewUnstartedServer(nil)
	// Its turns end first, as they do with the shell, so a test that fails
	// halfway leaves none running.
	ctx, stop := context.WithCancel(context.Background())
	s, err := openShell(ctx, a, data, srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	s.Routes(mux)
	s.remoteRoutes(mux)
	s.viewRoutes(mux)
	srv.Config.Handler = s.hosts(mux)
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(func() { stop(); a.Close(); s.turns.running.Wait() })
	return &shellEnv{t: t, s: s, base: srv.URL, token: "shell-token", data: data, h: srv.Config.Handler}
}

func obj(props ...string) map[string]any {
	p := map[string]any{}
	for _, k := range props {
		p[k] = map[string]any{"type": "string"}
	}
	return map[string]any{"type": "object", "properties": p}
}

func textOf(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	if r.StructuredContent != nil {
		raw, _ := json.Marshal(r.StructuredContent)
		b.Write(raw)
	}
	return b.String()
}

// mcpStandIn is an app's MCP server with two tools.
func mcpStandIn() *httptest.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "stand-in", Version: "1"}, nil)
	for _, name := range []string{"lookup", "relay"} {
		s.AddTool(&mcp.Tool{Name: name, Description: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name}}}, nil
			})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
	return httptest.NewServer(h)
}

// reply is what a test reads of an answer: its status and its headers, its
// body already read and closed.
type reply struct {
	StatusCode int
	Header     http.Header
}

func (e *shellEnv) do(method, path, body string, header map[string]string) (reply, string) {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.base+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	for k, v := range header {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return reply{StatusCode: res.StatusCode, Header: res.Header}, string(b)
}

// An installed app: listed with its icon, its files served, its one
// document saved over the revision it was read at, and nothing without the
// token or from another site.
func TestShellAppsAndState(t *testing.T) {
	e := newShell(t)
	origin := e.s.appOrigin("demo")
	if res, b := e.do("GET", "/shell/apps", "", nil); res.StatusCode != 200 || !strings.Contains(b, `"icon":"`+origin+`/apps/demo/icon.svg"`) ||
		!strings.Contains(b, `"url":"`+origin+`/apps/demo/#token=`+e.s.appToken("demo")+`"`) || strings.Contains(b, "graph") {
		t.Fatalf("apps: %d %s", res.StatusCode, b)
	}
	if res, b := e.do("GET", "/apps/demo/", "", map[string]string{"Host": strings.TrimPrefix(origin, "http://")}); res.StatusCode != 200 || b != "<p>demo</p>" {
		t.Fatalf("page: %d %q", res.StatusCode, b)
	}
	if e.s.g.Node("demo_send") == nil || e.s.g.Client("demo.manifest.api") == nil {
		t.Fatal("the app's graph wasn't added")
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", map[string]string{"Authorization": "Bearer wrong"}); res.StatusCode != 401 {
		t.Fatalf("without the token: %d", res.StatusCode)
	}
	res, b := e.do("GET", "/shell/apps/demo/state", "", nil)
	first := res.Header.Get("ETag")
	if res.StatusCode != 200 || b != "null" || first == "" {
		t.Fatalf("empty state: %d %q %q", res.StatusCode, b, first)
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/state", `{"a":1}`, map[string]string{"If-Match": `"old"`}); res.StatusCode != 412 {
		t.Fatalf("stale save: %d", res.StatusCode)
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/state", `{"a":1}`, map[string]string{"If-Match": first, "Origin": "http://127.0.0.1.elsewhere.example"}); res.StatusCode != 403 {
		t.Fatalf("another site's save: %d", res.StatusCode)
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/state", `not json`, map[string]string{"If-Match": first}); res.StatusCode != 400 {
		t.Fatalf("not JSON: %d", res.StatusCode)
	}
	res, _ = e.do("PUT", "/shell/apps/demo/state", `{"a":1}`, map[string]string{"If-Match": first, "Origin": e.base})
	saved := res.Header.Get("ETag")
	if res.StatusCode != 204 || saved == "" || saved == first {
		t.Fatalf("save: %d %q", res.StatusCode, saved)
	}
	if res, b := e.do("GET", "/shell/apps/demo/state", "", nil); b != `{"a":1}` || res.Header.Get("ETag") != saved {
		t.Fatalf("saved state: %q %q", b, res.Header.Get("ETag"))
	}
	if res, b := e.do("GET", "/", "", nil); res.StatusCode != 200 || !strings.Contains(b, "<html") {
		t.Fatalf("the shell's page: %d", res.StatusCode)
	}
}

// An app's folders: written, listed and read inside it, never outside, and
// removed.
func TestShellFolders(t *testing.T) {
	e := newShell(t)
	if res, _ := e.do("POST", "/shell/folders/demo/goal-1?op=write&path=notes/a.txt", "hello", nil); res.StatusCode != 204 {
		t.Fatalf("write: %d", res.StatusCode)
	}
	if res, b := e.do("GET", "/shell/folders/demo/goal-1?op=list&path=notes", "", nil); res.StatusCode != 200 || !strings.Contains(b, `"name":"a.txt"`) {
		t.Fatalf("list: %d %s", res.StatusCode, b)
	}
	if _, b := e.do("GET", "/shell/folders/demo/goal-1?op=read&path=notes/a.txt", "", nil); b != "hello" {
		t.Fatalf("read: %q", b)
	}
	if res, _ := e.do("GET", "/shell/folders/demo/goal-1?op=read&path=../../../token", "", nil); res.StatusCode == 200 {
		t.Fatal("read outside the folder")
	}
	if res, _ := e.do("POST", "/shell/folders/demo/..?op=write&path=x", "x", nil); res.StatusCode < 400 {
		t.Fatalf("a folder named ..: %d", res.StatusCode)
	}
	// A dotted name is a runtime's or git's settings, which the app's turn would run in its folder.
	for _, path := range []string{
		"/shell/folders/demo/goal-1?op=write&path=.claude/settings.json",
		"/shell/folders/demo/goal-1?op=write&path=notes/.git/config",
		"/shell/folders/demo/goal-1?op=mkdir&path=.codex",
		"/shell/folders/demo/.git?op=mkdir&path=objects",
	} {
		if res, _ := e.do("POST", path, "{}", e.as("demo", nil)); res.StatusCode < 400 {
			t.Fatalf("%s: %d", path, res.StatusCode)
		}
	}
	if _, err := os.Stat(filepath.Join(e.data, "folders", "demo", ".git")); !os.IsNotExist(err) {
		t.Fatal("a folder named .git was made")
	}
	if res, _ := e.do("DELETE", "/shell/folders/demo/goal-1", "", nil); res.StatusCode != 204 {
		t.Fatalf("remove: %d", res.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(e.data, "folders", "demo", "goal-1")); !os.IsNotExist(err) {
		t.Fatal("the folder is still there")
	}
}

// standIn puts a stand-in Claude Code on PATH: it writes its arguments, and
// the files they name, where the test reads them, then waits for the test's
// word ("go"), and ends with that word's contents as its answer.
func standIn(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	bin, out := t.TempDir(), t.TempDir()
	// Block on an explicit response. Keeping the pipe open makes a failed
	// or stopped stand-in unable to strand the test while opening its writer.
	name := filepath.Join(out, "go")
	cmd := exec.CommandContext(t.Context(), "mkfifo", "go")
	cmd.Dir = out
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(name, os.O_RDWR, 0) //nolint:gosec // private named pipe created above
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pipe.Close() })
	script := `#!/bin/sh
out="` + out + `"
printf '%s\n' "$@" > "$out/args"
prev=""
for a in "$@"; do
	case "$prev" in
	--mcp-config) cp "$a" "$out/mcp.json" ;;
	--append-system-prompt-file) cp "$a" "$out/instructions" ;;
	esac
	prev="$a"
done
cat > "$out/prompt"
pwd > "$out/cwd"
echo '{"type":"system","subtype":"init","session_id":"sess-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Working on it"}]}}'
: > "$out/ready"
IFS= read -r answer < "$out/go"
printf '{"type":"result","subtype":"success","result":"%s"}\n' "$answer"
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil { //nolint:gosec // the stand-in harness must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

func waitFile(t *testing.T, p string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(p); err == nil { //nolint:gosec // a file the test's stand-in writes in its own temporary folder
			return string(b)
		}
		runtime.Gosched()
	}
	t.Fatalf("%s never came", p)
	return ""
}

type sse struct {
	name string
	data map[string]any
}

func readEvents(body io.Reader, ch chan<- sse) {
	sc := bufio.NewScanner(body)
	var name string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var d map[string]any
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d)
			ch <- sse{name, d}
		}
	}
	close(ch)
}

func next(t *testing.T, ch <-chan sse, name string) sse {
	t.Helper()
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				t.Fatalf("the stream ended before %s", name)
			}
			if e.name == name {
				return e
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s event", name)
		}
	}
}

// A turn: Claude Code started headless in the app's folder with the
// shell's MCP server for the turn alone; its function answered by the page,
// its graph tool held in the outbox, tagged with the app and the folder,
// until a person approves it, sent as they edited it; its session told; a second turn in the same
// folder refused while it runs.
func TestShellTurn(t *testing.T) {
	out := standIn(t)
	e := newShell(t)
	// This tool targets a service. A page may ask for a turn, but
	// cannot bind the tool directly or grant itself a standing rule.
	checkPageToolRefused(t, e)
	decisions := make(chan gates.BoxItem, 4)
	e.s.srv.OnDecision(func(it gates.BoxItem) {
		e.s.heard(it)
		if it.Node == "demo_send" {
			select {
			case decisions <- it:
			default:
			}
		}
	})
	spec := `{"app":"demo","runtime":"claude-code","prompt":"Do it","instructions":["Be brief."],"folder":"goal-1",
		"tools":[{"name":"demo_send","mode":"ask","wait":30}],
		"functions":[{"name":"label","description":"Label the task.","input":{"type":"object","properties":{"text":{"type":"string"}}}}]}`
	req, err := http.NewRequestWithContext(t.Context(), "POST", e.base+"/shell/turns", strings.NewReader(spec))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("start: %v %v", err, res)
	}
	defer func() { _ = res.Body.Close() }()
	ch := make(chan sse, 64)
	go readEvents(res.Body, ch)
	turnID, _ := next(t, ch, "turn").data["turn"].(string)
	if s := next(t, ch, "session"); s.data["session"] != "sess-1" {
		t.Fatalf("session: %v", s.data)
	}
	waitFile(t, filepath.Join(out, "ready"))
	args := waitFile(t, filepath.Join(out, "args"))
	// Its MCP server, and none of the person's own (--strict-mcp-config).
	for _, want := range []string{"--mcp-config", "--strict-mcp-config", "--allowedTools\nmcp__webapps", "--append-system-prompt-file"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args lack %q:\n%s", want, args)
		}
	}
	// What has quotes or many lines is in a file, so the arguments pass any launcher as they are.
	if strings.ContainsAny(args, `{"`) {
		t.Fatalf("args with quotes:\n%s", args)
	}
	if got := waitFile(t, filepath.Join(out, "instructions")); got != "Be brief." {
		t.Fatalf("instructions: %q", got)
	}
	// The shell adds nothing else of its own to the harness.
	for _, not := range []string{"--permission-mode", "--sandbox"} {
		if strings.Contains(args, not) {
			t.Fatalf("args have %q:\n%s", not, args)
		}
	}
	if p := waitFile(t, filepath.Join(out, "prompt")); p != "Do it" {
		t.Fatalf("prompt: %q", p)
	}
	cwd := strings.TrimSpace(waitFile(t, filepath.Join(out, "cwd")))
	want, _ := filepath.EvalSymlinks(filepath.Join(e.data, "folders", "demo", "goal-1"))
	if cwd != want {
		t.Fatalf("cwd %q, not %q", cwd, want)
	}
	if res, _ := e.do("POST", "/shell/turns", spec, nil); res.StatusCode != 409 {
		t.Fatalf("a second turn in the folder: %d", res.StatusCode)
	}

	var cfg struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	_ = json.Unmarshal([]byte(waitFile(t, filepath.Join(out, "mcp.json"))), &cfg)
	url := cfg.MCPServers["webapps"].URL
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "stand-in", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 3 || !slices.ContainsFunc(tools.Tools, func(t *mcp.Tool) bool { return t.Name == "graph_result" }) {
		t.Fatalf("tools: %v %v", err, tools)
	}

	// The function: the page answers it.
	got := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, _ := c.CallTool(ctx, &mcp.CallToolParams{Name: "label", Arguments: map[string]any{"text": "Mail"}})
		got <- r
	}()
	call := next(t, ch, "call")
	if call.data["name"] != "label" {
		t.Fatalf("call: %v", call.data)
	}
	if res, _ := e.do("POST", "/shell/turns/answer", fmt.Sprintf(`{"id":%q,"result":"labelled"}`, call.data["id"]), nil); res.StatusCode != 204 {
		t.Fatalf("answer: %d", res.StatusCode)
	}
	if r := <-got; textOf(r) != "labelled" {
		t.Fatalf("function result: %q", textOf(r))
	}

	// The tool: held in the outbox for the person, with the turn's origin.
	go func() {
		r, _ := c.CallTool(ctx, &mcp.CallToolParams{Name: "demo_send", Arguments: map[string]any{"text": "hi"}})
		got <- r
	}()
	var item gates.BoxItem
	deadline := time.Now().Add(10 * time.Second)
	for item.ID == "" && time.Now().Before(deadline) {
		_, b := e.do("GET", "/boxes", "", nil)
		var list []gates.BoxItem
		_ = json.Unmarshal([]byte(b), &list)
		for _, it := range list {
			if it.Box == "outbox" && it.Status == "pending" {
				item = it
			}
		}
		runtime.Gosched()
	}
	if item.App != "demo" || item.Folder != "goal-1" || item.Turn != turnID {
		t.Fatalf("held item's origin: %+v", item)
	}
	// Approved as the person edited it: that is what is sent.
	if res, _ := e.do("POST", "/boxes/"+item.ID+"/approve", `{"by":"test","arguments":{"text":"edited"}}`, nil); res.StatusCode != 200 {
		t.Fatalf("approve: %d", res.StatusCode)
	}
	if r := <-got; !strings.Contains(textOf(r), "/send") || !strings.Contains(textOf(r), "edited") || strings.Contains(textOf(r), `\"hi\"`) {
		t.Fatalf("tool result: %q", textOf(r))
	}
	for _, box := range []string{"outbox", "inbox"} {
		select {
		case decided := <-decisions:
			if decided.App != "demo" || decided.Turn != turnID || decided.Box != box {
				t.Fatalf("wrong %s decision: %+v", box, decided)
			}
		default:
			t.Fatalf("turn bypassed %s", box)
		}
	}
	if tool := next(t, ch, "tool"); tool.data["name"] != "demo_send" {
		t.Fatalf("tool event: %v", tool.data)
	}

	if err := os.WriteFile(filepath.Join(out, "go"), []byte("All done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := next(t, ch, "done")
	if done.data["ok"] != true || done.data["text"] != "All done" || done.data["session"] != "sess-1" {
		t.Fatalf("done: %v", done.data)
	}
	if _, b := e.do("GET", "/shell/turns?app=demo", "", nil); !strings.Contains(b, `"endedAt"`) {
		t.Fatalf("list: %s", b)
	}
	// An app executes callbacks on receipt. Reopening the task must not
	// repeat an action the page already answered. Owner history stays intact.
	replay := "/shell/turns?turn=" + turnID
	if res, b := e.do("GET", replay, "", e.as("demo", nil)); res.StatusCode != 200 ||
		strings.Contains(b, "event: call\n") || !strings.Contains(b, "event: tool\n") || !strings.Contains(b, "event: done\n") {
		t.Fatal("app replay repeated a settled action or lost later events")
	}
	if _, b := e.do("GET", replay, "", nil); strings.Count(b, "event: call\n") != 1 {
		t.Fatal("owner history lost the original action")
	}
	// The files the run read are gone with it.
	lines := strings.Split(args, "\n")
	for i, l := range lines {
		if l == "--mcp-config" && i+1 < len(lines) {
			if _, err := os.Stat(filepath.Dir(lines[i+1])); !os.IsNotExist(err) {
				t.Fatalf("the run's files are kept: %s (%v)", lines[i+1], err)
			}
		}
	}
}

// An app's granted address: reached exactly, its answer passed back as it
// came, with the page's Authorization; any other address, or method, refused.
func TestShellGrantedAddress(t *testing.T) {
	var auth, got string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		auth, got = r.Header.Get("Authorization"), r.Method+" "+r.URL.Path+" "+string(b)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	old := reachTransport
	reachTransport = api.Client().Transport
	defer func() { reachTransport = old }()
	e := newShell(t)
	app := map[string]any{"id": "demo", "name": "Demo", "https": []map[string]any{{"name": "feedback", "method": "POST", "url": api.URL + "/v1/feedback"}}}
	b, _ := json.Marshal(app)
	if err := os.WriteFile(filepath.Join(e.data, "apps", "demo", "app.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := installFolder(e.data, appDir(e.data, "demo"), nil); err != nil {
		t.Fatal(err)
	}
	if _, b := e.do("GET", "/shell/apps/demo/https", "", nil); !strings.Contains(b, `"name":"feedback"`) {
		t.Fatalf("grants: %s", b)
	}
	res, body := e.do("POST", "/shell/apps/demo/https/feedback", `{"text":"hi"}`, map[string]string{"X-Authorization": "Signature a.1.b", "Content-Type": "application/json"})
	if res.StatusCode != 201 || body != `{"ok":true}` || res.Header.Get("Date") == "" || res.Header.Get("X-Webapps-Shell") != "" {
		t.Fatalf("answer: %d %q", res.StatusCode, body)
	}
	if auth != "Signature a.1.b" || got != `POST /v1/feedback {"text":"hi"}` {
		t.Fatalf("sent: %q %q", auth, got)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/https/feedback", "", nil); res.StatusCode != 405 || res.Header.Get("X-Webapps-Shell") != "refused" {
		t.Fatalf("another method: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", "/shell/apps/demo/https/elsewhere", "", nil); res.StatusCode != 403 {
		t.Fatalf("an address not granted: %d", res.StatusCode)
	}
}

// A connection an app registers: an API's calls as nodes of the graph, its
// inputs filled into its headers (never its environment's), the API's own
// names for arguments; off, then on; removed with its nodes.
func TestShellConnection(t *testing.T) {
	var got *http.Request
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		writeJSON(w, 200, map[string]any{"ok": true})
	}))
	defer api.Close()
	t.Setenv("SHELL_SECRET", "leaked")
	e := newShell(t)
	conn := map[string]any{"app": "demo", "id": "books", "kind": "http", "title": "Books", "base_url": api.URL,
		"headers": map[string]string{"X-Key": "{key}", "X-Env": "${SHELL_SECRET}"}, "meta": map[string]any{"v": 1},
		"nodes": map[string]any{"find": map[string]any{"description": "Find books.", "annotations": map[string]any{"readOnlyHint": true},
			"behind": map[string]any{"call": map[string]any{"method": "GET", "path": "/books?fixed=1", "query": []string{"q"}, "rename": map[string]string{"q": "$search"}}}}}}
	b, _ := json.Marshal(conn)
	if res, body := e.do("POST", "/shell/connections", string(b), nil); res.StatusCode != 200 || !strings.Contains(body, `"enabled":false`) || !strings.Contains(body, `"meta":{"v":1}`) {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	if e.s.g.Node("books_find") != nil {
		t.Fatal("a connection that is off has nodes")
	}
	if res, _ := e.do("POST", "/shell/connections/demo/books/inputs", `{"inputs":{"key":"k-1"}}`, nil); res.StatusCode != 200 {
		t.Fatalf("inputs: %d", res.StatusCode)
	}
	res, body := e.do("POST", "/shell/connections/demo/books/enable", "", nil)
	if res.StatusCode != 200 || !strings.Contains(body, `"graphName":"books_find"`) || !strings.Contains(body, `"filled":["key"]`) || strings.Contains(body, "k-1") {
		t.Fatalf("enable: %d %s", res.StatusCode, body)
	}
	n := e.s.g.Node("books_find")
	r, err := e.s.g.Plan(n, map[string]any{"q": "go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.SendContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("X-Key") != "k-1" || strings.Contains(fmt.Sprint(got.Header), "leaked") || got.URL.Query().Get("$search") != "go" || got.URL.Query().Get("fixed") != "1" {
		t.Fatalf("sent: %v %v", got.Header, got.URL)
	}
	// Described anew at its address it keeps its values; at another, they
	// don't follow it there.
	if _, body := e.do("POST", "/shell/connections", string(b), nil); !strings.Contains(body, `"filled":["key"]`) {
		t.Fatalf("described anew: %s", body)
	}
	conn["base_url"] = "https://elsewhere.example"
	moved, _ := json.Marshal(conn)
	if _, body := e.do("POST", "/shell/connections", string(moved), nil); !strings.Contains(body, `"filled":[]`) {
		t.Fatalf("moved, its values kept: %s", body)
	}
	if res, _ := e.do("POST", "/shell/connections/demo/books/remove", "", nil); res.StatusCode != 200 || e.s.g.Node("books_find") != nil {
		t.Fatalf("remove: %d", res.StatusCode)
	}
}

// An app's own connection finds its tools on the app's word, once: nothing of
// it waits for the person, and startup doesn't send it again.
func TestShellConnectionDiscoveredOnce(t *testing.T) {
	srv := mcpStandIn()
	t.Cleanup(srv.Close)
	e := newShell(t)
	if res, body := e.do("POST", "/shell/connections", `{"app":"demo","id":"srv","kind":"mcp","url":"`+srv.URL+`","enabled":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	e.s.srv.StartDiscoveries(t.Context())
	_, body := e.do("GET", "/boxes?all=1", "", nil)
	var items []gates.BoxItem
	outbox := 0
	if json.Unmarshal([]byte(body), &items) != nil {
		t.Fatal(body)
	}
	for _, it := range items {
		if it.App != "demo" || it.Status == "pending" || it.Box == "outbox" && it.DecidedBy != "demo" {
			t.Fatalf("an item not the app's, waiting, or not its decision: %s", body)
		}
		if it.Box == "outbox" {
			outbox++
		}
	}
	if outbox != 1 {
		t.Fatalf("discovered %d times: %s", outbox, body)
	}
}

// The shell's chat is the person's own Claude Code, as they set it up: none
// of their servers or settings kept out, none of the graph's tools, the
// shell's own (an app installed from a folder, live on the home), and its
// permission questions asked of the person in the chat.
func TestShellChatIsTheirOwnAgent(t *testing.T) {
	out := standIn(t)
	e := newShell(t)
	if err := e.s.g.Replace("fixture", nil, map[string]*graph.Node{"clock_now": {Description: "The time."}}); err != nil {
		t.Fatal(err)
	}
	spec := `{"app":"shell","runtime":"claude-code","prompt":"Make me an app","folder":"chat",
		"functions":[{"name":"show_apps","description":"Shows apps in the window.","input":{"type":"object"}}]}`
	req, err := http.NewRequestWithContext(t.Context(), "POST", e.base+"/shell/turns", strings.NewReader(spec))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("start: %v %v", err, res)
	}
	defer func() { _ = res.Body.Close() }()
	ch := make(chan sse, 64)
	go readEvents(res.Body, ch)
	waitFile(t, filepath.Join(out, "ready"))
	args := waitFile(t, filepath.Join(out, "args"))
	if !strings.Contains(args, "--mcp-config") || !strings.Contains(args, "--permission-prompt-tool\nmcp__webapps__permission") {
		t.Fatalf("args:\n%s", args)
	}
	// WebApps' one rule for an app, and nothing else of its own.
	if got := waitFile(t, filepath.Join(out, "instructions")); got != appRule {
		t.Fatalf("instructions: %q", got)
	}
	for _, not := range []string{"--strict-mcp-config", "--allowedTools", "--permission-mode"} {
		if strings.Contains(args, not) {
			t.Fatalf("args have %q:\n%s", not, args)
		}
	}

	var cfg struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	_ = json.Unmarshal([]byte(waitFile(t, filepath.Join(out, "mcp.json"))), &cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "stand-in", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: cfg.MCPServers["webapps"].URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "add_connector,app_api,ask_user,deploy_app,install_app,list_apps,list_connectors,permission,read_app,show_apps" {
		t.Fatalf("the chat's tools: %v", names)
	}

	// An app it made, installed from its folder: on the home at once.
	src := t.TempDir()
	for name, body := range map[string]string{"app.json": `{"id":"notes","name":"Notes","version":"0.1.0"}`, "index.html": "<p>notes</p>"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "install_app", Arguments: map[string]any{"folder": src}})
	if err != nil || r.IsError || !strings.Contains(textOf(r), "Installed Notes 0.1.0") {
		t.Fatalf("install: %v %q", err, textOf(r))
	}
	if _, b := e.do("GET", "/shell/apps", "", nil); !strings.Contains(b, `"id":"notes"`) {
		t.Fatalf("apps: %s", b)
	}
	if r, _ := c.CallTool(ctx, &mcp.CallToolParams{Name: "install_app", Arguments: map[string]any{"folder": "relative"}}); !r.IsError {
		t.Fatalf("a relative folder installed: %q", textOf(r))
	}

	// Credentials in command arguments must never reach the owner page.
	private, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "permission", Arguments: map[string]any{
		"tool_name": "Bash", "input": map[string]any{"command": "test-run --token EXAMPLE_VALUE"},
	}})
	if err != nil || !strings.Contains(textOf(private), `"behavior":"deny"`) {
		t.Fatal("sensitive command was not refused")
	}
	for {
		notice := next(t, ch, "progress")
		if strings.Contains(fmt.Sprint(notice.data), "EXAMPLE_VALUE") {
			t.Fatal("sensitive command appeared in the conversation")
		}
		if notice.data["name"] == "private_command" {
			break
		}
	}

	// Its permission question: the person answers it in the chat.
	got := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, _ := c.CallTool(ctx, &mcp.CallToolParams{Name: "permission", Arguments: map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "ls"}}})
		got <- r
	}()
	call := next(t, ch, "call")
	if call.data["name"] != "permission" {
		t.Fatalf("call: %v", call.data)
	}
	answer := fmt.Sprintf(`{"id":%q,"result":{"behavior":"allow","updatedInput":{"command":"ls"}}}`, call.data["id"])
	if res, _ := e.do("POST", "/shell/turns/answer", answer, nil); res.StatusCode != 204 {
		t.Fatalf("answer: %d", res.StatusCode)
	}
	if r := <-got; textOf(r) != `{"behavior":"allow","updatedInput":{"command":"ls"}}` {
		t.Fatalf("permission: %q", textOf(r))
	}

	if err := os.WriteFile(filepath.Join(out, "go"), []byte("Made it\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if done := next(t, ch, "done"); done.data["ok"] != true || done.data["savedApp"] != "notes" {
		t.Fatalf("done: %v", done.data)
	}
}

// No app may be the shell's own: its chat is the person's own agent.
func TestNoAppIsTheShell(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "app.json"), []byte(`{"id":"shell","name":"Mine now"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := installFolder(t.TempDir(), src, nil); err == nil {
		t.Fatal(`an app installed as "shell"`)
	}
}

// A Claude Code or Codex the person adds the shell to (/mcp) has the shell's
// own tools beside the graph's.
func TestOwnToolsAtMCP(t *testing.T) {
	e := newShell(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "stand-in", Version: "1"}, nil).Connect(ctx, e.mcpTransport(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "list_apps"})
	if err != nil || r.IsError || !strings.Contains(textOf(r), "demo: Demo 1.0.0") {
		t.Fatalf("list_apps: %v %q", err, textOf(r))
	}
}

func startupServer(t *testing.T) *gates.Server {
	t.Helper()
	g, err := graph.Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := gates.NewServer(g, gates.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv
}

// An app shipped beside the program is installed once at each version it is
// shipped at, and a folder that isn't an app is passed over.
func TestShippedApps(t *testing.T) {
	shipped, data := t.TempDir(), t.TempDir()
	srv := startupServer(t)
	ship := func(version, page string) {
		dir := filepath.Join(shipped, "desk")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"app.json": `{"id":"desk","name":"Desk","version":"` + version + `"}`, "index.html": page} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(shipped, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	page := func() string {
		b, _ := os.ReadFile(filepath.Join(data, "apps", "desk", "index.html")) //nolint:gosec // the test's own temporary folder
		return string(b)
	}
	if got, err := scanShipped(data, filepath.Join(shipped, "none"), srv, nil); err != nil || len(got) != 0 {
		t.Fatalf("no shipped folder: %v %v", got, err)
	}
	ship("1.0.0", "one")
	if got, err := scanShipped(data, shipped, srv, nil); err != nil || len(got) != 1 || got[0].ID != "desk" || page() != "one" {
		t.Fatalf("first: %v %v %q", got, err, page())
	}
	ship("1.0.0", "changed, same version")
	if got, _ := scanShipped(data, shipped, srv, nil); len(got) != 0 || page() != "one" {
		t.Fatalf("same version installed again: %v %q", got, page())
	}
	ship("1.1.0", "two")
	if got, _ := scanShipped(data, shipped, srv, nil); len(got) != 1 || page() != "two" {
		t.Fatalf("new version: %v %q", got, page())
	}
}

// An app kept before WebApps recorded where its apps came from is started over
// by a newer one shipped with the program: the old one's document and folders
// go, and it is kept as shipped from then on. One with a record of its own
// stays the person's.
func TestShippedStartsOverAppKeptBeforeRecords(t *testing.T) {
	shipped, data, src := t.TempDir(), t.TempDir(), t.TempDir()
	srv := startupServer(t)
	write := func(dir, id, version, page string) {
		backupWrite(t, filepath.Join(dir, id, "app.json"), `{"id":"`+id+`","name":"`+id+`","version":"`+version+`"}`)
		backupWrite(t, filepath.Join(dir, id, "index.html"), page)
	}
	write(src, "desk", "1.0.0", "kept")
	write(src, "notes", "1.0.0", "the person's")
	for _, id := range []string{"desk", "notes"} {
		if _, err := installFolder(data, filepath.Join(src, id), nil); err != nil {
			t.Fatal(err)
		}
	}
	// As an older WebApps kept desk: no record of it in apps.json.
	all, err := readMetaChecked(data)
	if err != nil {
		t.Fatal(err)
	}
	delete(all, "desk")
	b, _ := json.Marshal(all)
	if err := writeAtomic(filepath.Join(data, "apps.json"), b); err != nil {
		t.Fatal(err)
	}
	backupWrite(t, filepath.Join(data, "state", "desk.json"), `{"doc":"old"}`)
	backupWrite(t, filepath.Join(data, "folders", "desk", "old.txt"), "old")

	write(shipped, "desk", "1.0.0", "same version")
	if pending, err := scanShipped(data, shipped, nil, nil); err != nil || len(pending) != 0 {
		t.Fatalf("same version pending: %v %v", pending, err)
	}
	write(shipped, "desk", "2.0.0", "shipped")
	write(shipped, "notes", "2.0.0", "shipped notes")
	if pending, err := scanShipped(data, shipped, nil, nil); err != nil || len(pending) != 1 || pending[0].ID != "desk" {
		t.Fatalf("pending: %v %v", pending, err)
	}
	if got, err := scanShipped(data, shipped, srv, nil); err != nil || len(got) != 1 || got[0].ID != "desk" {
		t.Fatalf("installed: %v %v", got, err)
	}
	backupCheck(t, filepath.Join(appDir(data, "desk"), "index.html"), "shipped")
	for _, gone := range []string{filepath.Join(data, "state", "desk.json"), filepath.Join(data, "folders", "desk")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s stayed: %v", gone, err)
		}
	}
	if m := metaOf(data, "desk"); m.Kind != "shipped" || m.Installation == "" {
		t.Fatalf("desk is kept as %+v", m)
	}
	backupCheck(t, filepath.Join(appDir(data, "notes"), "index.html"), "the person's")
	// From then on it updates as shipped: in place, keeping what it has.
	backupWrite(t, filepath.Join(data, "state", "desk.json"), `{"doc":"new"}`)
	write(shipped, "desk", "2.1.0", "shipped again")
	if got, err := scanShipped(data, shipped, srv, nil); err != nil || len(got) != 1 {
		t.Fatalf("update: %v %v", got, err)
	}
	backupCheck(t, filepath.Join(appDir(data, "desk"), "index.html"), "shipped again")
	backupCheck(t, filepath.Join(data, "state", "desk.json"), `{"doc":"new"}`)
}

func (e *shellEnv) mcpTransport() *mcp.StreamableClientTransport {
	e.t.Helper()
	tok, err := os.ReadFile(filepath.Join(e.data, "mcp-tokens"))
	if err != nil {
		e.t.Fatal(err)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	return &mcp.StreamableClientTransport{Endpoint: e.base + "/mcp", HTTPClient: &http.Client{Transport: tokenTransport{headers: h, next: http.DefaultTransport}}}
}
