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
	"cmp"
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
	"github.com/matapao/webapps-shell/internal/textutil"
)

// turnSpec is a turn as an app asks for it.
type turnSpec struct {
	Installation    *string  `json:"installation,omitempty"`
	App             string   `json:"app"`
	Runtime         string   `json:"runtime"` // claude-code | codex
	Prompt          string   `json:"prompt"`
	Instructions    []string `json:"instructions,omitempty"`
	Folder          string   `json:"folder,omitempty"` // "none": a scratch folder, removed after
	Session         string   `json:"session,omitempty"`
	Model           string   `json:"model,omitempty"`
	uses            []toolUse
	Tools           []json.RawMessage `json:"tools,omitempty"` // a name, or {name, mode: on | ask, wait, instance, as}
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
	cancel       context.CancelFunc
	calls        map[string]chan funcAnswer
	nCalls       int
	asks         chan struct{}
	dir          string // the folder it works in, where the agents it asks work too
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
	if !t.Ended.IsZero() { // its "done" is its last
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

// makeFolder is the folder a turn that makes the app works in: the app's own.
func makeFolder(id string) string { return "make:" + id }

// makingLocked says whether a turn makes the app now.
func (ts *turns) makingLocked(id string) bool { return ts.busyLocked("shell", makeFolder(id)) }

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
		app := cmp.Or(t.spec.Make, t.spec.App)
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
	if spec.App == "shell" && spec.Runtime == "claude-code" {
		spec.Functions = append(slices.Clone(spec.Functions), permissionFunc)
	}
	if err := ts.validateTurnTools(&spec); err != nil {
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
		if _, ok := ts.s.installed(spec.Make); !ok {
			return nil, errors.New("no such app")
		}
		m := metaOf(ts.s.data, spec.Make)
		if spec.Installation != nil && *spec.Installation != m.Installation {
			return nil, errors.New("the app was replaced, reload it")
		}
		if m.Locked {
			return nil, errLocked
		}
		spec.Folder = makeFolder(spec.Make)
	}
	if spec.Folder == "" || spec.Folder == "none" {
		spec.Folder = "none"
		spec.Session = ""
	} else if spec.Session != "" && !ts.ownsSession(spec) {
		return nil, errors.New("this session is not available in this folder")
	}
	if spec.Folder != "none" && ts.busyLocked(spec.App, spec.Folder) {
		return nil, errBusy
	}
	if !ts.admitLocked(spec.App) {
		return nil, errTooManyTurns
	}
	if spec.App == "shell" {
		spec.Tools, spec.uses = nil, nil
	}
	encoded, err := json.Marshal(spec)
	if err != nil || len(encoded) > 16<<20 {
		return nil, errors.New("the turn request is too large")
	}
	t := &turn{requestBytes: len(encoded), ID: "turn-" + randID()[:12], spec: spec, Started: time.Now(), calls: map[string]chan funcAnswer{}}
	t.cond = sync.NewCond(&t.mu)
	most := 4 // asks at once: four, or as many as the app asks for up to maxAsks
	if g := spec.Graph; g != nil && g.MostAsks > maxAsks {
		most = maxAsks
	} else if g != nil && g.MostAsks > 0 {
		most = g.MostAsks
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

// Reserve space for the most recent completed turn of each app first.
// A busy app may use spare history without crowding out every quieter app.
func (ts *turns) admitLocked(app string) bool {
	active, own, kept, used := 0, 0, 0, 0
	type entry struct {
		id    string
		bytes int
	}
	retain := func(e entry) {
		if kept >= 200-maxActiveTurns || used+e.bytes > maxHistoryBytes {
			delete(ts.byID, e.id)
			return
		}
		kept++
		used += e.bytes
	}
	seen := map[string]bool{}
	var older []entry
	for _, id := range slices.Backward(ts.order) {
		t := ts.byID[id]
		if t == nil {
			continue
		}
		t.mu.Lock()
		running, size := t.Ended.IsZero(), t.eventBytes+t.requestBytes
		t.mu.Unlock()
		owner := t.spec.App
		switch {
		case running:
			active++
			if owner == app {
				own++
			}
		case seen[owner]:
			older = append(older, entry{id, size})
		default:
			seen[owner] = true
			retain(entry{id, size})
		}
	}
	for _, e := range older {
		retain(e)
	}
	ts.order = slices.DeleteFunc(ts.order, func(id string) bool { return ts.byID[id] == nil })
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
		ts.s.note(activity{Kind: "turn", App: spec.App, Folder: spec.Folder, Text: "A turn " + word + ": " + textutil.Clip(textutil.FirstLine(text+failure), 160)})
		t.emitLocked("done", data)
		t.Ended = time.Now()
		t.failed = !ok || t.overflow
		t.mu.Unlock()
		t.cancel()
	}
	var dir string
	var err error
	switch {
	case spec.Make != "":
		dir = appDir(ts.s.data, spec.Make)
	case spec.Folder == "none":
		dir, err = os.MkdirTemp("", "webapps-shell-turn-")
		if temp := dir; err == nil {
			defer func() { _ = os.RemoveAll(temp) }()
		}
	default:
		dir, err = ts.s.folder(spec.App, spec.Folder, true)
	}
	if err != nil {
		t.emit("turn", map[string]any{"turn": t.ID})
		ended(false, "", "Could not open the working folder.")
		return
	}
	t.mu.Lock()
	t.dir = dir
	t.mu.Unlock()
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
	if own && spec.Runtime == "claude-code" {
		permissionTool = "mcp__webapps__" + permissionFunc.Name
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
		Session: spec.Session, Model: spec.Model, MCPURL: url,
		Own: own, AppFiles: spec.Make != "", PermissionTool: permissionTool,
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
		if revision, err = commitApp(ts.s.data, spec.Make, textutil.Clip(textutil.FirstLine(spec.Prompt), 72)); err != nil {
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
	ts.s.storage.changed(cmp.Or(spec.Make, spec.App))
	ended(res.OK, res.Text, res.Err)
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
	// It answers in the turn's folder, reading what the turn made there; the turn waits for it before the
	// folder goes.
	t.mu.Lock()
	dir := t.dir
	t.mu.Unlock()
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
		if !readObject(w, r, 16<<20, &spec) {
			return
		}
		if !mine(w, r, spec.App) {
			return
		}
		if !s.deviceCurrent(r, spec.App) {
			http.NotFound(w, r)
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
		if !readObject(w, r, 16<<20, &body) {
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
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		t := ts.find(r, body.Turn)
		if t == nil || t.ended() {
			writeJSON(w, 404, map[string]any{"error": "no such turn running"})
			return
		}
		t.cancel()
		w.WriteHeader(204)
	}))
	mux.HandleFunc("/mcp/turn/{key}", func(w http.ResponseWriter, r *http.Request) {
		if !gates.LocalMCP(w, r) {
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
	stop := context.AfterFunc(gone, func() {
		t.mu.Lock()
		t.cond.Broadcast()
		t.mu.Unlock()
	})
	defer stop()
	i := after
	for {
		t.mu.Lock()
		for i >= len(t.events) && t.Ended.IsZero() && gone.Err() == nil {
			t.cond.Wait()
		}
		batch := append([]event(nil), t.events[min(i, len(t.events)):]...)
		done := !t.Ended.IsZero() && i+len(batch) >= len(t.events)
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

// turnOfCall is the turn a function call's id (<turn>-c<n>) is of: a turn's
// own id may hold "-c" too.
func turnOfCall(id string) string { return id[:max(strings.LastIndex(id, "-c"), 0)] }

// find is the turn id, when the request may see it: the person any, an app
// its own.
func (ts *turns) find(r *http.Request, id string) *turn {
	ts.mu.Lock()
	t := ts.byID[id]
	ts.mu.Unlock()
	if t == nil || !gates.Sees(callerOf(r), t.spec.App) || !ts.s.deviceCurrent(r, t.spec.App) {
		return nil
	}
	return t
}
