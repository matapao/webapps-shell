package shell

// An app's turns: one prompt run by an agent runtime (Claude Code or Codex,
// headless) in a folder of the app's, going on in its session. The shell sets
// the harness up for it, the same way for every app: how much it may do on
// its own in its folder, and one MCP server of the shell's for this turn
// alone, which holds what the app gave the turn and nothing else:
//
//   - its tools: nodes of the graph, each call gated by the outbox and inbox
//     as any other, tagged with the app, the folder and the turn, and waited
//     for while a person decides (on the app's own card, or in the shell's);
//   - its functions: tools the app's page answers while the turn runs;
//   - the other agents it may ask (an app's graph of nodes): each answers on
//     its own runtime in the same folder, reading it and writing nothing.
//
// The turn's events stream to the page that started it; a kept turn goes on
// when that page goes, and any page of the app attaches to it again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

// turnSpec is a turn as an app asks for it.
type turnSpec struct {
	Installation    *string           `json:"installation,omitempty"`
	App             string            `json:"app"`
	Runtime         string            `json:"runtime"` // claude-code | codex
	Prompt          string            `json:"prompt"`
	Instructions    []string          `json:"instructions,omitempty"`
	Folder          string            `json:"folder,omitempty"` // "none": a scratch folder, removed after
	Session         string            `json:"session,omitempty"`
	Model           string            `json:"model,omitempty"`
	Tools           []json.RawMessage `json:"tools,omitempty"` // a name, or {name, mode: on | ask, wait}
	SkipUnavailable bool              `json:"skipUnavailable,omitempty"`
	Functions       []funcSpec        `json:"functions,omitempty"`
	Graph           *turnGraph        `json:"graph,omitempty"`
	Files           []struct {
		Path string `json:"path"`
		Name string `json:"name,omitempty"`
	} `json:"files,omitempty"`
	Keep bool `json:"keep,omitempty"`
	// Make: the app the shell's own turn changes, in the app's own folder; each turn that changed it is a revision.
	Make string `json:"make,omitempty"`
}

type funcSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Input       map[string]any `json:"input"`
}

// maxAsks is the most asks a turn has running at once, whatever its app asks for.
const (
	maxAsks         = 64
	maxActiveTurns  = 24
	maxAppTurns     = 6
	maxEvents       = 2048
	maxEventBytes   = 4 << 20
	maxHistoryBytes = 64 << 20
)

type turnGraph struct {
	Entry    string      `json:"entry"`
	Nodes    []graphNode `json:"nodes"`
	MostAsks int         `json:"mostAsks,omitempty"`
}

type graphNode struct {
	ID           string   `json:"id"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description,omitempty"`
	Instructions []string `json:"instructions,omitempty"`
	Exports      []string `json:"exports,omitempty"`
	Run          *struct {
		Runtime string `json:"runtime"`
	} `json:"run,omitempty"`
	Input map[string]any `json:"input,omitempty"`
}

// toolUse is one of a turn's tools, as it may use it.
type toolUse struct {
	node string
	on   bool          // sent with no one asked first
	wait time.Duration // how long a held call is waited for
}

// event is one event of a turn's stream.
type event struct {
	ID   int             `json:"id"`
	Name string          `json:"event"`
	Data json.RawMessage `json:"data"`
}

// turn is one turn, while it runs and until its end is read.
type turn struct {
	ID      string
	spec    turnSpec
	Started time.Time
	Ended   time.Time
	session string
	read    bool
	failed  bool // ended without its work done

	mu           sync.Mutex
	cond         *sync.Cond
	events       []event
	eventBytes   int
	requestBytes int
	overflow     bool
	done         bool
	cancel       context.CancelFunc
	calls        map[string]chan funcAnswer
	nCalls       int
	asks         chan struct{}
}

type funcAnswer struct {
	Result any    `json:"result"`
	Error  string `json:"error"`
}

func (t *turn) emit(name string, data map[string]any) {
	t.mu.Lock()
	t.emitLocked(name, data)
	t.mu.Unlock()
}

func (t *turn) ended() bool { t.mu.Lock(); defer t.mu.Unlock(); return !t.Ended.IsZero() }

func (t *turn) emitLocked(name string, data map[string]any) {
	if t.done {
		return
	}
	if t.overflow && name != "done" {
		return
	}
	b, err := json.Marshal(data)
	if t.overflow || err != nil || len(t.events) >= maxEvents || len(b) > maxEventBytes-t.eventBytes {
		t.overflow = true
		if name != "done" {
			if t.cancel != nil {
				t.cancel()
			}
			return
		}
		b, _ = json.Marshal(map[string]any{"ok": false, "error": "The turn reached its event limit."})
	} else {
		t.eventBytes += len(b)
	}
	// The SDK can annotate a result after the handler returns. Retain
	// only immutable wire bytes, exactly what the replay budget counts.
	t.events = append(t.events, event{ID: len(t.events) + 1, Name: name, Data: b})
	if name == "session" {
		t.session, _ = data["session"].(string)
	}
	t.cond.Broadcast()
}

// say tells the turn's stream what its runtime does.
func (t *turn) say(text string) { t.emit("activity", map[string]any{"text": text}) }

// turns are the shell's turns, and the MCP servers of those that run.
type turns struct {
	s        *shell
	base     context.Context // ends as the shell does, and every turn with it
	running  sync.WaitGroup
	mu       sync.Mutex
	byID     map[string]*turn
	order    []string
	stopping bool
	askSlots chan struct{}
	servers  map[string]http.Handler // by key, for /mcp/turn/{key}
}

func newTurns(ctx context.Context, s *shell) *turns {
	return &turns{s: s, base: ctx, askSlots: make(chan struct{}, maxAsks), byID: map[string]*turn{}, servers: map[string]http.Handler{}}
}

// busy says whether a turn of the app works in the folder now.
func (ts *turns) busyLocked(app, folder string) bool {
	for _, t := range ts.byID {
		if t.ended() {
			continue
		}
		if t.spec.App == app && t.spec.Folder == folder {
			return true
		}
	}
	return false
}

// appStatus is what the home shows on an app's tile: calls that wait for the
// person, turns that work now, and how the last turn ended since the person
// last opened it.
type appStatus struct {
	Waiting int  `json:"waiting,omitempty"`
	Working int  `json:"working,omitempty"`
	Done    bool `json:"done,omitempty"`
	Failed  bool `json:"failed,omitempty"`
}

// status is each app's, by its id: a maker's turn counts for the app it makes.
func (ts *turns) status(waiting map[string]int, seen func(app string) time.Time) map[string]appStatus {
	out := map[string]appStatus{}
	for app, n := range waiting {
		st := out[app]
		st.Waiting = n
		out[app] = st
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	type end struct {
		at     time.Time
		failed bool
	}
	last := map[string]end{}
	for _, id := range ts.order {
		t := ts.byID[id]
		if t == nil {
			continue
		}
		app := t.spec.App
		if t.spec.Make != "" {
			app = t.spec.Make
		}
		t.mu.Lock()
		e := end{t.Ended, t.failed}
		t.mu.Unlock()
		if e.at.IsZero() {
			st := out[app]
			st.Working++
			out[app] = st
			continue
		}
		if e.at.After(seen(app)) && e.at.After(last[app].at) {
			last[app] = e
		}
	}
	for app, e := range last {
		st := out[app]
		if st.Working == 0 {
			st.Done, st.Failed = !e.failed, e.failed
		}
		out[app] = st
	}
	return out
}

// Start begins a turn: it runs in the background, its events kept.
func (ts *turns) Start(spec turnSpec) (*turn, error) {
	if _, ok := agentruntimes.ForTurn(spec.Runtime); !ok {
		return nil, fmt.Errorf("runtime must be claude-code or codex, not %q", spec.Runtime)
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return nil, errors.New("a turn needs a prompt")
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	var theirs []string
	for _, u := range toolUses(spec.Tools) {
		if ts.othersTool(ts.resolveTool(u.node, spec.App), spec.App) {
			theirs = append(theirs, u.node)
		}
	}
	if len(theirs) > 0 {
		return nil, fmt.Errorf("these tools are another app's: %s", strings.Join(theirs, ", "))
	}
	if err := validateTurnTools(spec); err != nil {
		return nil, err
	}
	if spec.App == "" || spec.App == yours || !ts.s.activeApp(spec.App) {
		return nil, errors.New("no such app")
	}
	if ts.stopping || ts.base.Err() != nil {
		return nil, errors.New("WebApps is closing")
	}
	if spec.Make != "" {
		if spec.App != "shell" {
			return nil, errors.New("only WebApps' own turns make apps")
		}
		if spec.Installation != nil && *spec.Installation != metaOf(ts.s.data, spec.Make).Installation {
			return nil, errors.New("the app was replaced, reload it")
		}
		if _, ok := ts.s.installed(spec.Make); !ok {
			return nil, errors.New("no such app")
		}
		if metaOf(ts.s.data, spec.Make).Locked {
			return nil, errLocked
		}
		spec.Folder = "make:" + spec.Make
	}
	if spec.Folder == "" {
		spec.Folder = "none"
	}
	if spec.Folder != "none" && spec.Session != "" && !ts.ownsSession(spec) {
		return nil, errors.New("this session is not available in this folder")
	}
	if spec.Folder != "none" && ts.busyLocked(spec.App, spec.Folder) {
		return nil, errBusy
	}
	if !ts.admitLocked(spec.App) {
		return nil, errTooManyTurns
	}
	if spec.App == "shell" {
		spec.Tools = nil
		if spec.Runtime == "claude-code" {
			spec.Functions = append(slices.Clone(spec.Functions), permissionFunc)
		}
	}
	encoded, err := json.Marshal(spec)
	if err != nil || len(encoded) > 16<<20 {
		return nil, errors.New("the turn request is too large")
	}
	t := &turn{requestBytes: len(encoded), ID: "turn-" + randID()[:12], spec: spec, Started: time.Now(), calls: map[string]chan funcAnswer{}}
	t.cond = sync.NewCond(&t.mu)
	most := 4
	if spec.Graph != nil && spec.Graph.MostAsks > 0 {
		most = min(spec.Graph.MostAsks, maxAsks)
	}
	t.asks = make(chan struct{}, most)
	ctx, cancel := context.WithTimeout(ts.base, 3*time.Hour)
	t.cancel = cancel
	ts.byID[t.ID] = t
	ts.order = append(ts.order, t.ID)
	ts.s.note(activity{Kind: "turn", App: spec.App, Folder: spec.Folder, Text: "A turn of " + runtimeName(spec.Runtime) + " started"})
	ts.running.Go(func() { ts.run(ctx, t) })
	return t, nil
}

var errTooManyTurns = errors.New("too many turns running, try again when one finishes")

// Do not let one long-lived turn pin every completed turn after it.
func (ts *turns) admitLocked(app string) bool {
	active, own, used := 0, 0, 0
	drop := map[string]bool{}
	for i, id := range slices.Backward(ts.order) {
		t := ts.byID[id]
		if t == nil {
			drop[id] = true
			continue
		}
		t.mu.Lock()
		ended, bytes := !t.Ended.IsZero(), t.eventBytes+t.requestBytes
		t.mu.Unlock()
		if !ended {
			active++
			if t.spec.App == app {
				own++
			}
			continue
		}
		if used+bytes > maxHistoryBytes || len(ts.order)-i-len(drop) > 200-maxActiveTurns {
			drop[id] = true
			delete(ts.byID, id)
		} else {
			used += bytes
		}
	}
	ts.order = slices.DeleteFunc(ts.order, func(id string) bool { return drop[id] })
	return active < maxActiveTurns && own < maxAppTurns
}

var errBusy = errors.New("a turn of the app already works in that folder")

// run is the turn, start to end.
func (ts *turns) run(ctx context.Context, t *turn) {
	spec := t.spec
	revision := "" // a maker's turn that changed its app: the revision it made
	ended := func(ok bool, text, failure string) {
		data := map[string]any{"ok": ok, "text": text}
		if revision != "" {
			data["revision"] = revision
		}
		t.mu.Lock()
		if t.session != "" && spec.Folder != "none" {
			data["session"] = t.session
		}
		if failure != "" {
			data["error"] = failure
		}
		if ctx.Err() == context.Canceled {
			data["cancelled"] = true
		}
		word := "ended"
		if !ok || t.overflow {
			word = "failed"
		}
		ts.s.note(activity{Kind: "turn", App: spec.App, Folder: spec.Folder, Text: "A turn " + word + ": " + clip(firstLine(text+failure), 160)})
		t.Ended = time.Now()
		t.emitLocked("done", data)
		t.done = true
		t.failed = !ok || t.overflow
		t.mu.Unlock()
		t.cancel()
	}
	dir := ""
	var err error
	switch {
	case spec.Make != "":
		dir = appDir(ts.s.data, spec.Make)
	case spec.Folder == "none":
		tmp, terr := os.MkdirTemp("", "webapps-shell-turn-")
		dir, err = tmp, terr
		if err == nil {
			defer func() { _ = os.RemoveAll(tmp) }()
		}
	default:
		dir, err = ts.s.folder(spec.App, spec.Folder, true)
	}
	if err != nil {
		t.emit("turn", map[string]any{"turn": t.ID})
		ended(false, "", "Could not open the working folder.")
		return
	}
	before := "" // a maker's app's newest revision as the turn starts
	if spec.Make != "" {
		before = head(ts.s.data, spec.Make)
	}
	origin := &graph.Origin{App: spec.App, Folder: spec.Folder, Turn: t.ID}
	// The shell's own chat is the person's own Claude Code or Codex, as they set it up: none of the graph's tools
	// (an app's are its own turns', and no assistant uses an app), the shell's own (appTools), and Claude Code's
	// permission questions asked of the person in the chat.
	own := spec.App == "shell"
	permissionTool := ""
	if own {
		if spec.Runtime == "claude-code" {
			permissionTool = "mcp__webapps__" + permissionFunc.Name
		}
	}
	exposed, unavailable := ts.exposed(t)
	turnEvent := map[string]any{"turn": t.ID}
	if len(unavailable) > 0 {
		if !spec.SkipUnavailable {
			t.emit("turn", turnEvent)
			ended(false, "", "These tools aren't in the graph now: "+strings.Join(unavailable, ", "))
			return
		}
		turnEvent["unavailable"] = unavailable
	}
	t.emit("turn", turnEvent)
	srv := ts.server(t, origin, exposed, "")
	if own {
		ts.s.addAppTools(srv)
	}
	key, stop := ts.serve(ctx, srv)
	url := "http://" + ts.s.addr + "/mcp/turn/" + key
	prompt := spec.Prompt
	if spec.Session == "" && len(spec.Files) > 0 {
		var b strings.Builder
		b.WriteString(prompt + "\n")
		for _, f := range spec.Files {
			b.WriteString("\n" + f.Path)
		}
		prompt = b.String()
	}
	instructions := spec.Instructions
	if own || spec.Make != "" {
		instructions = append(slices.Clone(instructions), appRule)
	}
	res := agentruntimes.Headless{Runtime: spec.Runtime, Dir: dir, Prompt: prompt, Instructions: instructions,
		Session: map[bool]string{true: "", false: spec.Session}[spec.Folder == "none"], Model: spec.Model, MCPURL: url,
		Own: own, PermissionTool: permissionTool,
		OnSession: func(id string) {
			if spec.Folder != "none" && ts.rememberSession(spec, id) {
				t.emit("session", map[string]any{"session": id})
			}
		},
		OnActivity: t.say}.Run(ctx)
	stop() // cancel and drain nested work before committing a maker's changes
	ts.s.srv.ForgetTurnResults(t.ID)
	if spec.Make != "" {
		// What the turn changed in the app, kept as a revision with the person's words.
		var err error
		if revision, err = commitApp(ts.s.data, spec.Make, clip(firstLine(spec.Prompt), 72)); err != nil {
			t.say("Its changes couldn't be kept as a revision: " + err.Error())
		}
		if now := head(ts.s.data, spec.Make); revision == "" && now != before {
			revision = now // the agent installed it itself (install_app): its revision is the turn's
		}
		if revision != "" || err != nil {
			if reloadErr := ts.s.reloadApp(spec.Make); reloadErr != nil {
				res.OK = false
				res.Err = strings.TrimSpace(res.Err + " The app's tools could not be loaded: " + reloadErr.Error())
			}
		}
	}
	// What the turn wrote in the app's folders, or in the app it made, is kept where the app is kept.
	if spec.Make != "" {
		ts.s.storage.changed(spec.Make)
	} else {
		ts.s.storage.changed(spec.App)
	}
	ended(res.OK, res.Text, res.Err)
}

// exposed is what the turn's own agent sees: the entry node's exports, or,
// without a graph, every tool and function it was given. Tools not in the
// graph now are named apart.
func (ts *turns) exposed(t *turn) (map[string]bool, []string) {
	out := map[string]bool{}
	var missing []string
	for _, u := range toolUses(t.spec.Tools) {
		if ts.resolveTool(u.node, t.spec.App) == nil {
			missing = append(missing, u.node)
		}
	}
	if g := t.spec.Graph; g != nil {
		for _, n := range g.Nodes {
			if n.ID == g.Entry {
				for _, e := range n.Exports {
					out[e] = true
				}
			}
		}
		return out, missing
	}
	for _, f := range t.spec.Functions {
		out[f.Name] = true
	}
	for _, u := range toolUses(t.spec.Tools) {
		out[u.node] = true
	}
	return out, missing
}

// permissionFunc answers Claude Code's permission questions in the shell's
// chat (--permission-prompt-tool): the page asks the person, and answers
// {"behavior": "allow", "updatedInput": …} or {"behavior": "deny", "message": …}.
var permissionFunc = funcSpec{Name: "permission", Description: "Asks the person whether a tool may run.",
	Input: map[string]any{"type": "object", "properties": map[string]any{
		"tool_name": strProp("The tool"), "input": map[string]any{"type": "object", "description": "Its input"},
	}, "required": []string{"tool_name", "input"}}}

// appRule is WebApps' one rule for how an app is made, for the turns that
// make or change one (a maker's, and the shell's own): what it is, and that it
// carries what it uses.
const appRule = "A WebApps app is a folder: index.html is its page, valid HTML, with its CSS, scripts and pictures beside it " +
	"(relative paths), and app.json. Any framework or library the app uses goes in its folder too, copied or built, " +
	"so it loads nothing from elsewhere and works offline."

// maxWait is the longest a turn's tool call waits for the person, in
// seconds: under the 300 an agent's harness waits on a quiet tool (Claude
// Code's), so the call answers that it is held, and stays held, before then.
const maxWait = 280

func toolUses(raw []json.RawMessage) []toolUse {
	var out []toolUse
	for _, r := range raw {
		var name string
		if json.Unmarshal(r, &name) == nil {
			out = append(out, toolUse{node: name, on: true, wait: maxWait * time.Second})
			continue
		}
		var o struct {
			Name string `json:"name"`
			Mode string `json:"mode"`
			Wait int    `json:"wait"`
		}
		if json.Unmarshal(r, &o) == nil && o.Name != "" {
			wait := maxWait
			if o.Wait > 0 && o.Wait <= maxWait {
				wait = o.Wait
			}
			out = append(out, toolUse{node: o.Name, on: o.Mode != "ask", wait: time.Duration(wait) * time.Second})
		}
	}
	return out
}

// server is the MCP server one agent of the turn reaches: what `exposed`
// names of the turn's tools, functions and asks. ask is the ask whose agent
// it is, or "" for the turn's own.
func (ts *turns) server(t *turn, origin *graph.Origin, exposed map[string]bool, ask string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "webapps", Title: "WebApps", Version: graph.Version}, nil)
	gs, g := ts.s.srv, ts.s.g
	generation := ts.s.appHost(origin.App)
	_, installation, _ := strings.Cut(generation, ".")
	paging := false
	for _, u := range toolUses(t.spec.Tools) {
		n := ts.resolveTool(u.node, origin.App)
		if n == nil || !exposed[u.node] {
			continue
		}
		if !paging {
			gs.AddTurnResult(srv, t.ID)
			paging = true
		}
		tool := gs.Tool(n)
		if n.LocalName != "" && g.AppOf(n) == origin.App {
			tool.Name = n.LocalName
		}
		srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ts.resolveTool(u.node, origin.App) != n || ts.s.appHost(origin.App) != generation {
				return errorResult("%s changed or is no longer in the graph. Start a new turn.", u.node), nil
			}
			if ts.othersTool(n, origin.App) {
				return errorResult("%s is another app's now.", u.node), nil
			}
			args := argsOf(req.Params.Arguments)
			by := ""
			if unasked(u, g.AppOf(n), origin.App) {
				by = origin.App + "'s rule for " + n.Name
			}
			callOrigin := *origin
			callOrigin.Installation = installation
			callOrigin.CanSend = func() bool {
				return ts.s.appHost(origin.App) == generation && ts.resolveTool(u.node, origin.App) == n && !ts.othersTool(n, origin.App) && ts.s.activeApp(origin.App) && ts.s.activeApp(g.AppOf(n))
			}
			res, h := gs.Dispatch(req, n, args, &callOrigin, by) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
			if h != nil {
				res = ts.awaitHeld(ctx, t, h.ID, u.wait)
			}
			out := gs.DeliverForTurn(res, t.ID)
			t.emit("tool", map[string]any{"name": tool.Name, "arguments": graph.Redact(args), "result": out})
			return out, nil
		})
	}
	for _, f := range t.spec.Functions {
		if !exposed[f.Name] {
			continue
		}
		input := f.Input
		if input == nil {
			input = map[string]any{"type": "object"}
		}
		srv.AddTool(&mcp.Tool{Name: f.Name, Description: f.Description, InputSchema: input},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return ts.function(ctx, t, f.Name, argsOf(req.Params.Arguments), ask), nil
			})
	}
	if g := t.spec.Graph; g != nil && ask == "" {
		for _, n := range g.Nodes {
			if n.Run == nil || n.ID == g.Entry || !exposed[n.ID] {
				continue
			}
			input := n.Input
			if input == nil {
				input = map[string]any{"type": "object", "properties": map[string]any{"question": strProp("What to ask")}, "required": []string{"question"}}
			}
			srv.AddTool(&mcp.Tool{Name: n.ID, Title: n.Title, Description: n.Description, InputSchema: input},
				func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return ts.askNode(ctx, t, origin, n, argsOf(req.Params.Arguments)), nil
				})
		}
	}
	return srv
}

// awaitHeld waits for a held call to be decided and done, up to wait; then
// its result, or where it stands.
func (ts *turns) awaitHeld(ctx context.Context, t *turn, id string, wait time.Duration) *mcp.CallToolResult {
	deadline := time.Now().Add(wait)
	lastStage := ""
	for {
		h, ok := ts.s.srv.Held(id)
		if !ok || h.Owner != t.ID {
			return errorResult("This held call is no longer available.")
		}
		if h.Done {
			return h.Final
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			res := textResult(fmt.Sprintf("Held for a person to decide (%s): %s. It goes once they approve it; nothing more comes of it in this turn.", id, h.Stage))
			// The item it waits on, for the app to show the call where it
			// shows its work.
			res.StructuredContent = map[string]any{"held": map[string]any{"id": h.Waiting, "call": id, "stage": h.Stage}}
			return res
		}
		if h.Stage != lastStage {
			t.emit("activity", map[string]any{"text": "Waiting for you: " + h.Stage})
			lastStage = h.Stage
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// function asks the app's page to answer one of its functions.
func (ts *turns) function(ctx context.Context, t *turn, name string, args map[string]any, ask string) *mcp.CallToolResult {
	t.mu.Lock()
	t.nCalls++
	id := fmt.Sprintf("%s-c%d", t.ID, t.nCalls)
	ch := make(chan funcAnswer, 1)
	t.calls[id] = ch
	t.mu.Unlock()
	permission := t.spec.App == "shell" && name == permissionFunc.Name
	data := map[string]any{"id": id, "name": name, "arguments": args}
	if permission {
		data["arguments"] = graph.Redact(args)
	}
	if ask != "" {
		data["ask"] = ask
	}
	t.emit("call", data)
	defer func() {
		t.mu.Lock()
		delete(t.calls, id)
		t.mu.Unlock()
	}()
	select {
	case a := <-ch:
		if a.Error != "" {
			return errorResult("%s", a.Error)
		}
		if permission {
			answer, _ := a.Result.(map[string]any)
			if answer["behavior"] == "allow" {
				a.Result = map[string]any{"behavior": "allow", "updatedInput": args["input"]}
			} else {
				a.Result = map[string]any{"behavior": "deny", "message": "Permission denied"}
			}
		}
		if s, ok := a.Result.(string); ok {
			return textResult(s)
		}
		b, _ := json.Marshal(a.Result)
		return textResult(string(b))
	case <-ctx.Done():
		return errorResult("The turn ended before the app answered %s.", name)
	case <-time.After(15 * time.Minute):
		return errorResult("The app didn't answer %s.", name)
	}
}

// askNode runs another unit's agent on the question, in the turn's folder,
// reading it and writing nothing, with what its node exports.
func (ts *turns) askNode(ctx context.Context, t *turn, origin *graph.Origin, n graphNode, args map[string]any) *mcp.CallToolResult {
	select {
	case t.asks <- struct{}{}:
		defer func() { <-t.asks }()
	case <-ctx.Done():
		return errorResult("The turn ended.")
	}
	select {
	case ts.askSlots <- struct{}{}:
		defer func() { <-ts.askSlots }()
	case <-ctx.Done():
		return errorResult("The turn ended.")
	}
	if ctx.Err() != nil {
		return errorResult("The turn ended.")
	}
	question, _ := args["question"].(string)
	if question == "" {
		b, _ := json.Marshal(args)
		question = string(b)
	}
	t.mu.Lock()
	t.nCalls++
	id := fmt.Sprintf("%s-a%d", t.ID, t.nCalls)
	t.mu.Unlock()
	t.emit("ask", map[string]any{"state": "started", "node": n.ID, "ask": id, "question": question, "arguments": args})
	exposed := map[string]bool{}
	for _, e := range n.Exports {
		exposed[e] = true
	}
	key, stop := ts.serve(ctx, ts.server(t, origin, exposed, id))
	defer stop()
	var dir string
	var err error
	switch {
	case t.spec.Make != "":
		dir = appDir(ts.s.data, t.spec.Make)
	case t.spec.Folder == "none":
		dir, err = os.MkdirTemp("", "webapps-shell-ask-")
		if err == nil {
			defer func() { _ = os.RemoveAll(dir) }()
		}
	default:
		dir, err = ts.s.folder(t.spec.App, t.spec.Folder, true)
	}
	if err != nil {
		t.emit("ask", map[string]any{"state": "done", "node": n.ID, "ask": id, "ok": false, "error": "Could not open the working folder."})
		return errorResult("Could not open the working folder.")
	}
	runtime := t.spec.Runtime
	if _, ok := agentruntimes.ForTurn(n.Run.Runtime); ok {
		runtime = n.Run.Runtime
	}
	res := agentruntimes.Headless{Runtime: runtime, Dir: dir, Prompt: question, Instructions: n.Instructions,
		MCPURL: "http://" + ts.s.addr + "/mcp/turn/" + key, OnActivity: t.say}.Run(ctx)
	t.emit("ask", map[string]any{"state": "done", "node": n.ID, "ask": id, "text": res.Text, "ok": res.OK, "error": res.Err})
	if !res.OK {
		return errorResult("%s couldn't answer: %s", n.ID, res.Err)
	}
	return textResult(res.Text)
}

// serve gives an MCP server an address of its own, under a key only the
// agent it is for is given.
func (ts *turns) serve(parent context.Context, srv *mcp.Server) (string, func()) {
	key := randID() + randID()
	life, cancel := context.WithCancel(parent)
	var active sync.RWMutex
	// A runtime can exit without closing an MCP session. Scope every
	// method to its agent, including nested asks and the person's tools.
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			active.RLock()
			defer active.RUnlock()
			if err := life.Err(); err != nil {
				return nil, err
			}
			call, stop := context.WithCancel(ctx)
			unlink := context.AfterFunc(life, stop)
			defer func() { unlink(); stop() }()
			return next(call, method, req)
		}
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})
	ts.mu.Lock()
	ts.servers[key] = h
	ts.mu.Unlock()
	return key, func() {
		cancel()
		ts.mu.Lock()
		delete(ts.servers, key)
		ts.mu.Unlock()
		// New requests fail the check above. Wait for already admitted
		// methods outside ts.mu so nested servers can finish as well.
		active.Lock()
		defer active.Unlock()
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ------------------------------------------------------- MCP results ---

func argsOf(raw json.RawMessage) map[string]any {
	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// ------------------------------------------------------------ routes ---

// Routes: POST /shell/turns (a stream), GET /shell/turns (the list, or with
// ?turn= a turn's stream again), answers, stops, and the turns' MCP servers.
func (ts *turns) Routes(mux *http.ServeMux) {
	s := ts.s
	mux.HandleFunc("POST /shell/turns", s.guard(func(w http.ResponseWriter, r *http.Request) {
		// A device's own home starts no turn; an app's page there does
		// what its maker made it do, as on this computer.
		if r.Context().Value(deviceKey{}) != nil && callerOf(r) == "" {
			http.NotFound(w, r)
			return
		}
		var spec turnSpec
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&spec); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if !mine(w, r, spec.App) {
			return
		}
		t, err := ts.Start(spec) //nolint:contextcheck // a turn outlives the request that starts it: the page attaches to it again
		switch {
		case errors.Is(err, errTooManyTurns):
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": err.Error()})
			return
		case errors.Is(err, errBusy):
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		case err != nil:
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		ts.stream(w, r, t, 0, !spec.Keep)
	}))
	mux.HandleFunc("GET /shell/turns", s.guard(func(w http.ResponseWriter, r *http.Request) {
		if id := r.URL.Query().Get("turn"); id != "" {
			t := ts.find(r, id)
			if t == nil {
				writeJSON(w, 404, map[string]any{"error": "no such turn"})
				return
			}
			after := 0
			if value := r.URL.Query().Get("after"); value != "" {
				n, err := strconv.Atoi(value)
				t.mu.Lock()
				size := len(t.events)
				t.mu.Unlock()
				if err != nil || n < 0 || n > size {
					http.Error(w, "invalid event cursor", http.StatusBadRequest)
					return
				}
				after = n
			}
			ts.stream(w, r, t, after, false)
			return
		}
		app, who := r.URL.Query().Get("app"), callerOf(r)
		ts.mu.Lock()
		list := []map[string]any{}
		for _, id := range ts.order {
			t := ts.byID[id]
			if t == nil || (app != "" && t.spec.App != app) || !gates.Sees(who, t.spec.App) {
				continue
			}
			t.mu.Lock()
			item := map[string]any{"turn": t.ID, "app": t.spec.App, "folder": t.spec.Folder, "runtime": t.spec.Runtime,
				"startedAt": t.Started.UTC().Format(time.RFC3339Nano), "read": t.read, "kept": t.spec.Keep}
			if t.session != "" {
				item["session"] = t.session
			}
			if !t.Ended.IsZero() {
				item["endedAt"] = t.Ended.UTC().Format(time.RFC3339Nano)
			}
			t.mu.Unlock()
			list = append(list, item)
		}
		ts.mu.Unlock()
		writeJSON(w, 200, map[string]any{"turns": list})
	}))
	mux.HandleFunc("POST /shell/turns/answer", s.guard(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
			funcAnswer
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		t := ts.find(r, turnOfCall(body.ID))
		if t == nil {
			writeJSON(w, 404, map[string]any{"error": "no such call"})
			return
		}
		t.mu.Lock()
		ch := t.calls[body.ID]
		delete(t.calls, body.ID)
		t.mu.Unlock()
		if ch == nil {
			writeJSON(w, 404, map[string]any{"error": "that call was answered, or ended"})
			return
		}
		ch <- body.funcAnswer
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /shell/turns/stop", s.guard(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Turn string `json:"turn"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		t := ts.find(r, body.Turn)
		if t == nil || t.ended() {
			writeJSON(w, 404, map[string]any{"error": "no such turn running"})
			return
		}
		t.cancel()
		w.WriteHeader(204)
	}))
	mux.HandleFunc("/mcp/turn/{key}", func(w http.ResponseWriter, r *http.Request) {
		if !gates.LocalOnly(w, r) {
			return
		}
		ts.mu.Lock()
		h := ts.servers[r.PathValue("key")]
		ts.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// stream writes a turn's events after `after` as server-sent events, as they
// come, until its end. stopOnLeave: the reader going stops the turn.
func (ts *turns) stream(w http.ResponseWriter, r *http.Request, t *turn, after int, stopOnLeave bool) {
	fl, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	if fl != nil {
		fl.Flush()
	}
	gone := r.Context()
	go func() {
		<-gone.Done()
		t.mu.Lock()
		t.cond.Broadcast()
		t.mu.Unlock()
	}()
	i := after
	for {
		t.mu.Lock()
		for i >= len(t.events) && !t.done && gone.Err() == nil {
			t.cond.Wait()
		}
		batch := append([]event(nil), t.events[min(i, len(t.events)):]...)
		done := t.done && i+len(batch) >= len(t.events)
		t.mu.Unlock()
		for _, e := range batch {
			// The event type is server-defined and its data is JSON, never HTML.
			// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
			if _, err := fmt.Fprintf(w, "event: %s\nid: %d\ndata: %s\n\n", e.Name, e.ID, e.Data); err != nil {
				if stopOnLeave && !done {
					t.cancel()
				}
				return
			}
			i = e.ID
		}
		if fl != nil {
			fl.Flush()
		}
		if gone.Err() != nil {
			if stopOnLeave && !done {
				t.cancel()
			}
			return
		}
		if done {
			t.mu.Lock()
			t.read = true
			t.mu.Unlock()
			return
		}
	}
}

// unasked says whether a turn's call goes with no one asked: one the app
// turned on, of its own tools; any other asks the person.
func unasked(u toolUse, owner, app string) bool { return u.on && owner == app }

// turnOfCall is the turn a function call's id (<turn>-c<n>) is of: a turn's
// own id may hold "-c" too.
func turnOfCall(id string) string { return id[:max(strings.LastIndex(id, "-c"), 0)] }

// find is the turn id, when the request may see it: the person any, an app
// its own.
func (ts *turns) find(r *http.Request, id string) *turn {
	ts.mu.Lock()
	t := ts.byID[id]
	ts.mu.Unlock()
	if t == nil || !gates.Sees(callerOf(r), t.spec.App) {
		return nil
	}
	return t
}

// othersTool says whether n is another app's than app, or the person's own,
// and not one the person lets app use on their behalf: one no app brought is
// no one's.
func (ts *turns) othersTool(n *graph.Node, app string) bool {
	owner := ts.s.g.AppOf(n)
	client := ts.s.g.ClientOf(n)
	if n == nil {
		return false
	}
	if owner == "" {
		return app != "shell"
	}
	return owner != app && !ts.s.registry.Lets(client, app)
}

// Copies retain the names used by their page. Only a node belonging to the
// copy may shadow a global name. Authorization always checks that actual node.
func (ts *turns) resolveTool(name, app string) *graph.Node {
	g := ts.s.g
	if app != "" && app != "shell" {
		if local := g.Node(copyNodeName(app, name)); local != nil && local.LocalName != "" && local.LocalName == graph.Canon(name) && g.AppOf(local) == app {
			return local
		}
	}
	return g.Node(name)
}
