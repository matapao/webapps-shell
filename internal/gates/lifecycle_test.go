package gates

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/resources"
)

func TestRetiredCallsCannotPublishAnswers(t *testing.T) {
	for _, retired := range []string{"caller", "provider", "grant", "server"} {
		t.Run(retired, func(t *testing.T) {
			sent, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(sent)
				select {
				case <-r.Context().Done():
					close(cancelled)
				case <-release:
				}
				_, _ = io.WriteString(w, "late response")
			}))
			defer server.Close()
			defer close(release)
			s, mux, n := muxBefore(t, server.URL)
			r, err := s.g.Plan(n, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Origin = &graph.Origin{App: "caller", Turn: "old"}
			h := s.Start(n, r, "")
			ob := s.boxes.Settle(h.ID).Waiting
			if _, ok := s.Settled(ob, true); ok {
				t.Fatal("settled a request that was never sent")
			}
			if command(mux, "person", "/boxes/"+ob+"/approve", "{}") != 200 {
				t.Fatal("approval failed")
			}
			select {
			case <-sent:
			case <-time.After(10 * time.Second):
				t.Fatal("service never reached")
			}
			if _, ok := s.Settled(ob, true); ok {
				t.Fatal("settled a request that is still in flight")
			}
			switch retired {
			case "server":
				s.Close()
			case "grant":
				s.g.Revoke(r.Client, r.Origin.App)
			default:
				if err := s.ForgetApp(retired, nil); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-cancelled:
			case <-time.After(10 * time.Second):
				t.Fatal("retirement did not cancel the service call")
			}
			if it := s.boxes.Hold(h, "late", "inbox", r, TextResult("late response"), nil); it != nil {
				t.Fatal("retired call published an answer")
			}
			if retired == "server" {
				if _, ok := s.Held(h.ID); ok || len(s.boxes.List(false, "")) != 0 {
					t.Fatal("server kept a call after shutdown")
				}
				return
			}
			if end := s.boxes.Settle(h.ID); !end.Done || !end.Final.IsError || end.Stage != "withheld" && retired != "grant" {
				t.Fatal("the call was not stopped")
			}
			if retired != "grant" && (len(s.boxes.List(false, "caller")) != 0 || len(s.boxes.List(false, "provider")) != 0) {
				t.Fatal("a replacement can see the old items")
			}
			if it, ok := s.Settled(ob, false); !ok || it.Settled == nil || *it.Settled {
				t.Fatal("cannot settle an interrupted send")
			}
			if _, ok := s.Settled(ob, true); ok {
				t.Fatal("overwrote the original settlement")
			}
			if _, ok := s.Settled(ob, false); !ok {
				t.Fatal("could not repeat the same settlement")
			}
		})
	}
}

func TestWithdrawnPlanCannotCreateAnotherCard(t *testing.T) {
	s, _, n, hits := localMux(t)
	r, err := s.g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Origin = &graph.Origin{App: "provider"}
	if err := s.g.Replace(r.Client, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetApp("provider", nil); err != nil {
		t.Fatal(err)
	}
	h := s.boxes.Settle(s.Start(n, r, "").ID)
	if !h.Done || !h.Final.IsError || len(s.boxes.List(false, "")) != 0 || hits.Load() != 0 {
		t.Fatal("withdrawn plan reached the replacement's outbox")
	}
}

func TestBorrowedPermissionEndsWithShareAndCaller(t *testing.T) {
	s, mux, n, hits := localMux(t)
	var shared atomic.Bool
	c := *s.g.Client("provider.api")
	c.SharingRevision = func(app string) string {
		if app != "caller" {
			return ""
		}
		if shared.Load() {
			return "second"
		}
		return "first"
	}
	if err := s.g.PutClient(&c); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "rules")
	if err := s.LoadRules(file); err != nil {
		t.Fatal(err)
	}
	start := func() Held {
		return startAs(t, s, n, &graph.Origin{App: "caller", Turn: "turn"}, "")
	}
	h := start()
	for range 2 {
		if command(mux, "person", "/boxes/"+h.Waiting+"/always", `{"scope":"tool","by":"not the actor"}`) != 200 {
			t.Fatal("owner could not grant the borrowed call")
		}
		h = s.boxes.Settle(h.ID)
	}
	if !h.Done || h.Final.IsError || hits.Load() != 1 {
		t.Fatal("first request failed")
	}
	if h := start(); !h.Done || h.Final.IsError || hits.Load() != 2 {
		t.Fatal("same grant did not match")
	}
	shared.Store(true)
	h = start()
	if h.Waiting == "" || hits.Load() != 2 {
		t.Fatal("re-sharing reused a standing rule")
	}
	if err := s.ForgetApp("caller", func(graph.Rule) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if len(s.boxes.Rules()) != 0 || s.LoadRules(file) != nil || len(s.boxes.Rules()) != 0 {
		t.Fatal("caller permissions survived replacement")
	}
	if it, ok := s.ItemOf(h.Waiting, ""); !ok || it.App != "" || it.Status != "rejected" {
		t.Fatal("the original pending call was not archived for the person")
	}
	shared.Store(false)
	if h := start(); h.Waiting == "" || hits.Load() != 2 {
		t.Fatal("replacement reused prior permission")
	}
}

func TestStandingPermissionIsForOneInstallation(t *testing.T) {
	s, mux, n, hits := localMux(t)
	start := func(installation string) Held {
		return startAs(t, s, n, &graph.Origin{App: "provider", Turn: "turn", Installation: installation}, "")
	}
	h := start("")
	if command(mux, "person", "/boxes/"+h.Waiting+"/always", `{"scope":"tool"}`) != 200 {
		t.Fatal("could not grant permission")
	}
	if h = s.boxes.Settle(h.ID); !h.Done || h.Final.IsError {
		t.Fatal("first call failed")
	}
	if h = start(""); !h.Done || h.Final.IsError || hits.Load() != 2 {
		t.Fatal("existing permission did not match the same installation")
	}
	if h = start("next"); h.Waiting == "" || hits.Load() != 2 {
		t.Fatal("a new installation reused the previous permission")
	}
}

func TestDecodeSettlement(t *testing.T) {
	for _, body := range []string{"", "{}", "null", `{"arrived":null}`, `{"arrived":false}{}`, `{"arrived":1}`, `{"arrived":true,"Arrived":false}`, `{"arrived":true,"other":true}`, strings.Repeat(" ", 1<<20) + `{"arrived":true}`, `{"arrived":false}`, `{"arrived":true}`} {
		req := httptest.NewRequestWithContext(t.Context(), "POST", "/", strings.NewReader(body))
		got, ok := DecodeSettlement(httptest.NewRecorder(), req)
		want := body == `{"arrived":true}`
		if ok != (want || body == `{"arrived":false}`) || (ok && got != want) {
			t.Fatalf("unexpected settlement: %.60s", body)
		}
	}
}

func TestApprovalAttributionAndLogFailure(t *testing.T) {
	s, mux, n, _ := localMux(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "decisions")
	if err := s.KeepLog(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(log, log+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o700); err != nil {
		t.Fatal(err)
	}
	for caller, actor := range map[string]string{"person": "approver", "provider": "app provider"} {
		h := startAs(t, s, n, &graph.Origin{App: "provider"}, "")
		if command(mux, caller, "/boxes/"+h.Waiting+"/reject", `{"by":"someone else","note":"wait"}`) != 200 {
			t.Fatal("rejection failed")
		}
		it, ok := s.ItemOf(h.Waiting, "")
		if !ok || !it.AuditFailed || it.DecidedBy != actor || it.Note != "wait" {
			t.Fatalf("missing audit status or incorrect actor: %+v", it)
		}
	}
	if command(mux, "person", "/rules", `{"box":"outbox","by":"not the actor","decision":"deny"}`) != 200 || s.boxes.Rules()[0].By != "approver" {
		t.Fatal("manual rule accepted an unauthenticated identity")
	}
}

func turnPageReader(t *testing.T, s *Server, turn string, instances map[string]resources.Handle) *client {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s.AddTurnResult(srv, turn, instances)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &client{s: cs}
}

func TestTurnPagesStayWithTheTurn(t *testing.T) {
	s := &Server{maxChars: 7}
	first, other := turnPageReader(t, s, "one", nil), turnPageReader(t, s, "two", nil)
	want := strings.Repeat("ø字🌊a", 30)
	text := textOf(s.DeliverForTurn(TextResult(want), "one", "app", ""))
	var got strings.Builder
	for {
		if !utf8.ValidString(text) {
			t.Fatal("malformed page")
		}
		if last, ok := strings.CutSuffix(text, "\n(end of result)"); ok {
			got.WriteString(last)
			break
		}
		part, tail, ok := strings.Cut(text, "\n…")
		_, encoded, cue := strings.Cut(tail, "graph_result ")
		var args map[string]any
		if !ok || !cue || part == "" || got.Len() > len(want) || json.Unmarshal([]byte(encoded), &args) != nil {
			t.Fatalf("invalid continuation: %s", text)
		}
		if got.Len() == 0 {
			if _, r := other.call(t, "graph_result", args); !r.IsError {
				t.Fatal("another turn read this answer")
			}
			id, _ := args["id"].(string)
			for _, owner := range []string{"shell", "stdio", "mcp:one"} {
				if !s.page(id, 0, owner, nil).IsError {
					t.Fatal("unrelated principal read this answer")
				}
			}
			if _, r := first.call(t, "graph_result", map[string]any{"id": id, "offset": 1}); !r.IsError {
				t.Fatal("offset inside a character accepted")
			}
		}
		got.WriteString(part)
		text, _ = first.call(t, "graph_result", args)
	}
	if got.String() != want || pageSize("🌊x", 1) != len("🌊") {
		t.Fatal("paging changed the approved result")
	}
	s.ForgetTurnResults("one")
	if s.results.bytes != 0 || len(s.results.data) != 0 || len(s.results.ord) != 0 {
		t.Fatal("a completed turn retained its pages")
	}
}

type pageGrant struct {
	pages  *resultStore
	closed atomic.Bool
}

func (g *pageGrant) Close() { g.closed.Store(true) }

func (g *pageGrant) Active() bool {
	// The result store must never hold its lock while consulting a grant.
	if !g.pages.mu.TryLock() {
		return false
	}
	g.pages.mu.Unlock()
	return !g.closed.Load()
}

func TestTurnPagesRequireTheExportedInstance(t *testing.T) {
	s := &Server{maxChars: 10}
	a, b := &pageGrant{pages: &s.results}, &pageGrant{pages: &s.results}
	exports := map[string]resources.Handle{"a": a, "b": b, "": nil}
	all := turnPageReader(t, s, "one", exports)
	subset := turnPageReader(t, s, "one", map[string]resources.Handle{"a": a, "b": nil})
	other := turnPageReader(t, s, "two", exports)
	plain := turnPageReader(t, s, "one", nil)
	first := func(instance string) map[string]any {
		t.Helper()
		answer := &mcp.CallToolResult{StructuredContent: map[string]string{"data": strings.Repeat("x", 300)}}
		text := textOf(s.DeliverForTurn(answer, "one", "app", instance))
		_, raw, ok := strings.Cut(text, "graph_result ")
		var args map[string]any
		if !ok || json.Unmarshal([]byte(raw), &args) != nil {
			t.Fatal("missing continuation", text)
		}
		return args
	}
	left, right, base := first("a"), first("b"), first("")
	if first("a")["id"] != left["id"] || len(s.results.data) != 3 {
		t.Fatal("expected one page per instance despite identical content")
	}
	check := func(c *client, args map[string]any, allowed bool) {
		t.Helper()
		text, result := c.call(t, "graph_result", args)
		if result.IsError == allowed || strings.Contains(text, "xxxx") != allowed {
			t.Fatalf("continuation allowed=%t, got %q", allowed, text)
		}
	}
	check(all, base, true)
	check(plain, base, true)
	check(plain, left, false)
	check(other, left, false)
	check(subset, base, false)
	check(subset, right, false)
	check(subset, left, true)
	a.Close()
	check(all, left, false)
	check(subset, left, false)
	check(all, right, true)
	s.ForgetTurnResults("one")
	check(all, right, false)
}

func TestBusyCallerEvictsItsOwnContinuations(t *testing.T) {
	var pages resultStore
	first := pages.Put("pending", pageScope{owner: "turn:first", quota: "app:first"})
	for i := range maxPages {
		pages.Put(strconv.Itoa(i), pageScope{owner: "turn:" + strconv.Itoa(i), quota: "app:busy"})
	}
	if _, ok := pages.Get(first, "turn:first", nil); !ok || len(pages.data) != maxPages {
		t.Fatal("one busy turn displaced another turn's only continuation")
	}
	s, _, _ := muxBefore(t, "http://127.0.0.1:9")
	b := s.boxes
	quiet := b.newHeld("test", "one", "app:first")
	b.set(quiet, "done", TextResult("first"))
	busy := b.newHeld("test", "two", "app:busy")
	b.set(busy, "done", TextResult("second"))
	for i := range maxHeld - 2 {
		b.newHeld("test", "other", strconv.Itoa(i))
	}
	b.newHeld("test", "three", "app:busy")
	if _, ok := b.Held(quiet.ID); !ok {
		t.Fatal("a busy app displaced another app's only finished call")
	}
}

func TestPageStoreIsBoundedAcrossCallers(t *testing.T) {
	var s Server
	pages := &s.results
	const chunk = 1 << 20
	text := strings.Repeat("a", chunk)
	one := pageScope{owner: "turn:one", quota: "app:one"}
	first := pages.Put(text, one)
	// Overlapping slices give each page distinct text with one allocation.
	const count = maxResultBytes / chunk
	source := strings.Repeat("b", count) + text
	for i := range count - 1 {
		pages.Put(source[i:i+chunk], one)
	}
	survivor := pages.Put(text, pageScope{owner: "turn:two", quota: "app:two"})
	if _, ok := pages.Get(first, "turn:one", nil); ok || pages.bytes != maxResultBytes {
		t.Fatal("aggregate page budget was not enforced")
	}
	s.ForgetTurnResults("one")
	if got, ok := pages.Get(survivor, "turn:two", nil); !ok || got != text || pages.bytes != chunk || len(pages.ord) != 1 {
		t.Fatal("discarding a turn affected another owner's page")
	}
	for i := range maxPages {
		owner := "mcp:" + strconv.Itoa(i)
		pages.Put("b", pageScope{owner: owner, quota: owner})
	}
	if _, ok := pages.Get(survivor, "turn:two", nil); ok || pages.bytes != maxPages || len(pages.ord) != maxPages {
		t.Fatal("page count was not enforced")
	}
}

func TestStructuredTurnDataCanBePaged(t *testing.T) {
	s := &Server{maxChars: 50}
	data := map[string]any{"items": strings.Repeat("ø字", 100)}
	for _, answer := range []*mcp.CallToolResult{
		s.render(&graph.Node{}, &graph.Outcome{Data: data}),
		s.render(&graph.Node{}, &graph.Outcome{Text: "Summary", Data: data}),
		s.render(&graph.Node{}, &graph.Outcome{Text: `{"ok":true}`, Data: data}),
		{StructuredContent: data},
	} {
		page := s.DeliverForTurn(answer, "one", "app", "")
		text := textOf(page)
		if page.StructuredContent != nil || !strings.Contains(text, "graph_result ") || !strings.Contains(text, "items") || !utf8.ValidString(text) {
			t.Fatalf("structured answer not paged: %s", text)
		}
	}
}

func TestReadOnlyToolRejectsMisleadingHint(t *testing.T) {
	e := newEnv(t, "none", "")
	nodes := map[string]*graph.Node{"unsafe_hint": {Annotations: map[string]any{"readOnlyHint": true}, Behind: &graph.Behind{Client: "demo.test", Call: json.RawMessage(`{"method":"POST","path":"/refunds"}`)}}}
	var c graph.Client
	if err := json.Unmarshal([]byte(`{"kind":"http","base_url":"`+e.restURL+`"}`), &c); err != nil {
		t.Fatal(err)
	}
	if err := e.app.g.Replace("app:demo", map[string]*graph.Client{"demo.test": &c}, nodes); err != nil {
		t.Fatal(err)
	}
	n := e.app.g.Node("unsafe_hint")
	if e.app.Tool(n).Annotations.ReadOnlyHint {
		t.Fatal("POST advertised as read-only")
	}
	client := e.connect(nil)
	if _, result := client.call(t, "graph_call", map[string]any{"name": "unsafe_hint"}); !result.IsError || len(e.pending()) != 0 || len(e.rest.all()) != 0 {
		t.Fatal("graph_call accepted a write")
	}
}

func TestWarningMetadata(t *testing.T) {
	rc, flags := receivedOf(TextResult("ø https://example.invalid A@example.invalid password=" + marker))
	data, _ := json.Marshal(flags)
	if strings.Contains(string(data), marker) || len(flags) != 3 || flags[0].Code != "secret" || flags[1].Count != 1 || flags[2].Code != "emails" || rc.Chars != utf8.RuneCountInString(rc.Text) {
		t.Fatal("warning metadata leaked a match or omitted its kind and count")
	}
}

func TestRepeatedPollingKeepsTheSamePage(t *testing.T) {
	s, _, _, _ := localMux(t)
	h := s.boxes.newHeld("big", "stdio", "stdio")
	answer := TextResult(strings.Repeat("a", s.maxChars+500))
	s.boxes.set(h, "done", answer)
	read := func() string {
		t.Helper()
		task, err := s.taskView(h.ID, "complete", h.Owner)
		if err != nil {
			t.Fatal(err)
		}
		return textOf(task.Result)
	}
	first := read()
	if !strings.Contains(first, "graph_result") || read() != first || len(s.results.ord) != 1 {
		t.Fatal("polling consumed another page")
	}
	id := s.results.ord[0]
	page := s.results.data[id]
	page.expires = time.Unix(1, 0)
	s.results.data[id] = page
	if !s.page(id, 0, h.Owner, nil).IsError || read() == first || len(s.results.ord) != 1 {
		t.Fatal("repeat polling did not replace an expired reference")
	}
}
