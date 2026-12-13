package shell

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/matapao/webapps-shell/internal/graph"
)

// installNotes installs an app that offers a read, an action and a view.
func installNotes(t *testing.T, e *shellEnv) {
	t.Helper()
	installOffering(t, e, map[string]any{"id": "notes", "name": "Notes", "version": "1.0.0",
		"offers": map[string]any{
			"list_notes": map[string]any{"title": "List notes", "description": "The notes, newest first.", "read": "/notes"},
			"add_note": map[string]any{"title": "Add a note", "description": "Adds a note.", "view": "views/added.html",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
		}})
}

// installOffering installs the app app.json describes, with a page and a view.
func installOffering(t *testing.T, e *shellEnv, app map[string]any) {
	t.Helper()
	src := t.TempDir()
	b, _ := json.Marshal(app)
	files := map[string]string{"app.json": string(b), "index.html": "<p>page</p>", "views/added.html": "<p>Added</p>"}
	for name, body := range files {
		p := filepath.Join(src, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info, err := Install(e.data, src)
	if err != nil {
		t.Fatal(err)
	}
	info, _ = e.s.installed(info.ID)
	if err := e.s.placeApp(info); err != nil {
		t.Fatal(err)
	}
}

func callNode(t *testing.T, e *shellEnv, name string, args map[string]any) (*graph.Outcome, error) {
	t.Helper()
	n := e.s.g.Node(name)
	if n == nil {
		t.Fatalf("no node %s", name)
	}
	r, err := e.s.g.Plan(n, args)
	if err != nil {
		t.Fatal(err)
	}
	return r.Send()
}

func TestOffers(t *testing.T) {
	e := newShell(t)
	installNotes(t, e)

	// In the graph, each the app's: a read stays inside, the action passes the outbox; the view goes with it.
	list, add := e.s.g.Node("notes_list_notes"), e.s.g.Node("notes_add_note")
	if list == nil || add == nil {
		t.Fatalf("offers not in the graph: %v", e.s.g.Names())
	}
	if e.s.g.External(list) || !e.s.g.External(add) || !list.ReadOnly() || add.ReadOnly() {
		t.Fatalf("zones: list %v add %v", e.s.g.External(list), e.s.g.External(add))
	}
	if e.s.g.AppOf(add) != "notes" || add.Attach == nil || add.Attach.UI == nil || add.Attach.UI.HTML != "<p>Added</p>" {
		t.Fatalf("add: %s %+v", e.s.g.AppOf(add), add.Attach)
	}

	// A read: from the document, whether a page is open or not.
	st := e.s.state("notes")
	_, rev, _ := st.read()
	if _, _, err := st.write([]byte(`{"notes":[{"text":"milk"}]}`), rev); err != nil {
		t.Fatal(err)
	}
	if out, err := callNode(t, e, "notes_list_notes", nil); err != nil || out.Text != `[{"text":"milk"}]` {
		t.Fatalf("read: %v %v", out, err)
	}

	// An action with no page open: the agent is told to open it.
	if _, err := callNode(t, e, "notes_add_note", map[string]any{"text": "eggs"}); err == nil || !strings.Contains(err.Error(), "open Notes") {
		t.Fatalf("no page: %v", err)
	}

	// Another origin's page is told there is no such thing.
	if st, _ := pageReq(t, e, "GET", "notes", offersPath, "", "same-site"); st != 404 {
		t.Fatalf("another site's page: %d", st)
	}

	// Its page open: it is given the call and its answer is the result.
	res := pageOpen(t, e, "GET", "notes", offersPath, "", "same-origin")
	if res.StatusCode != 200 {
		t.Fatalf("stream: %d", res.StatusCode)
	}
	defer func() { _ = res.Body.Close() }()
	ch := make(chan sse, 8)
	go readEvents(res.Body, ch)
	for !e.s.answering.open("notes") { // the stream is joined before its first bytes are read
		runtime.Gosched()
	}
	done := make(chan *graph.Outcome, 1)
	go func() {
		out, err := callNode(t, e, "notes_add_note", map[string]any{"text": "eggs"})
		if err != nil {
			t.Error(err)
		}
		done <- out
	}()
	call := next(t, ch, "call")
	if args, _ := call.data["arguments"].(map[string]any); call.data["offer"] != "add_note" || args["text"] != "eggs" {
		t.Fatalf("call: %v", call.data)
	}
	id, _ := call.data["id"].(string)
	if st, _ := pageReq(t, e, "POST", "demo", offersPath, `{"id":"`+id+`","result":{"added":1}}`, "same-origin"); st != 404 {
		t.Fatalf("another app answered: %d", st)
	}
	if st, b := pageReq(t, e, "POST", "notes", offersPath, `{"id":"`+id+`","result":{"added":1}}`, "same-origin"); st != 204 {
		t.Fatalf("answer: %d %s", st, b)
	}
	if out := <-done; out == nil || out.Text != `{"added":1}` {
		t.Fatalf("result: %+v", out)
	}

	// Another app's turns use them only as the person lets it.
	if !e.s.turns.othersTool(add, "demo") {
		t.Fatal("demo uses notes' offers unasked")
	}
	if r, b := e.do("POST", "/shell/apps/notes/shares", `{"apps":["demo","notes","none"]}`, nil); r.StatusCode != 200 || !strings.Contains(b, `["demo"]`) {
		t.Fatalf("shares: %d %s", r.StatusCode, b)
	}
	if e.s.turns.othersTool(add, "demo") || e.s.turns.othersTool(add, "notes") {
		t.Fatal("shared, yet refused")
	}

	// The person's own agent uses them, each call through the gates; so does a view the person's page shows.
	if e.s.turns.othersTool(add, "shell") {
		t.Fatal("the person's own agent refused")
	}
	if r, b := e.do("POST", "/shell/offers/call", `{"view":"notes_add_note","name":"notes_list"}`, nil); r.StatusCode != 200 || !strings.Contains(b, `milk`) {
		t.Fatalf("a view's read: %d %s", r.StatusCode, b)
	}
	if r, b := e.do("POST", "/shell/offers/call", `{"view":"notes_add_note","name":"notes_add_note","arguments":{"text":"x"}}`, nil); r.StatusCode != 200 || !strings.Contains(b, "waits for your OK") {
		t.Fatalf("a view's action: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do("POST", "/shell/offers/call", `{"view":"notes_add_note","name":"demo_send"}`, nil); r.StatusCode != 404 {
		t.Fatalf("a tool no app offers: %d", r.StatusCode)
	}
	// A view calls what its own app offers alone: not another app's, and nothing without its app.
	installOffering(t, e, map[string]any{"id": "jots", "name": "Jots", "version": "1.0.0",
		"offers": map[string]any{"show_jot": map[string]any{"description": "Shows a jot.", "view": "views/added.html"}}})
	for _, body := range []string{`{"view":"jots_show_jot","name":"notes_list"}`, `{"name":"notes_list"}`, `{"view":"nothing","name":"notes_list"}`} {
		if r, b := e.do("POST", "/shell/offers/call", body, nil); r.StatusCode != 404 {
			t.Fatalf("%s: %d %s", body, r.StatusCode, b)
		}
	}
	// An app's service or connection named page is never what it offers.
	if _, ok := e.s.offerOwner("demo.page"); ok {
		t.Fatal("a client no app's offers made counts as offers")
	}
	if _, err := e.s.registry.Put(&connection{App: "notes", ID: "page", Kind: "mcp", URL: "https://example.com/mcp"}); err == nil {
		t.Fatal("a connection took the offers' name")
	}

	// The client every page imports.
	if st, b := pageReq(t, e, "GET", "notes", offersModule, "", "same-origin"); st != 200 || !strings.Contains(b, "EventSource") {
		t.Fatalf("module: %d", st)
	}
}

func TestOffersChecked(t *testing.T) {
	read := "notes"
	for name, o := range map[string]*Offer{
		"Bad Name": {Description: "x"},
		"no_words": {},
		"bad_read": {Description: "x", Read: &read},
		"far_view": {Description: "x", View: "../x.html"},
	} {
		if checkOffers(map[string]*Offer{name: o}) == nil {
			t.Errorf("%s passed", name)
		}
	}
	if v, ok := pointAt(map[string]any{"a/b": []any{1, map[string]any{"~": 2.0}}}, "/a~1b/1/~0"); !ok || v != 2.0 {
		t.Fatalf("pointer: %v %v", v, ok)
	}
}

// pageReq is a request of an app's page at its own origin, as a browser
// sends it: its status and body.
func pageReq(t *testing.T, e *shellEnv, method, app, path, body, site string) (int, string) {
	t.Helper()
	res := pageOpen(t, e, method, app, path, body, site)
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// pageOpen is pageReq's response, its body unread: a stream.
func pageOpen(t *testing.T, e *shellEnv, method, app, path, body, site string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, e.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(e.s.appOrigin(app), "http://")
	req.Header.Set("Sec-Fetch-Site", site)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
