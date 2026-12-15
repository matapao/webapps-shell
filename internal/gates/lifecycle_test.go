package gates

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

func TestRetiredCallsCannotPublishAnswers(t *testing.T) {
	for _, retired := range []string{"caller", "provider"} {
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
			defer s.g.Close()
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
			if err := s.ForgetApp(retired, nil); err != nil {
				t.Fatal(err)
			}
			select {
			case <-cancelled:
			case <-time.After(10 * time.Second):
				t.Fatal("retirement did not cancel the service call")
			}
			if it := s.boxes.Hold(h, "late", "inbox", r, TextResult("late response"), nil); it != nil {
				t.Fatal("retired call published an answer")
			}
			if end := s.boxes.Settle(h.ID); !end.Done || end.Stage != "withheld" || !end.Final.IsError {
				t.Fatal("the call was not stopped")
			}
			if len(s.boxes.List(false, "caller")) != 0 || len(s.boxes.List(false, "provider")) != 0 {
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
	defer s.g.Close()
	r, err := s.g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Origin = &graph.Origin{App: "provider"}
	s.g.RemoveClient(r.Client)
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
	defer s.g.Close()
	var shared atomic.Bool
	c := *s.g.Client("provider.api")
	c.SharingRevision = func() string {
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
	defer s.g.Close()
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
	defer s.g.Close()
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

func TestTurnPagesStayWithTheTurn(t *testing.T) {
	g, err := graph.Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(g, Options{MaxChars: 7})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(turn string) *client {
		srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		s.AddTurnResult(srv, turn)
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
	first, other := connect("one"), connect("two")
	want := strings.Repeat("ø字🌊a", 30)
	text := textOf(s.DeliverForTurn(TextResult(want), "one"))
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
				if !s.page(id, 0, owner).IsError {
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

func TestPageStoreIsBoundedAcrossCallers(t *testing.T) {
	var s Server
	pages := &s.results
	const chunk = 1 << 20
	text := strings.Repeat("a", chunk)
	first := pages.Put(text, "turn:one")
	for range maxResultBytes/chunk - 1 {
		pages.Put(text, "turn:one")
	}
	survivor := pages.Put(text, "turn:two")
	if _, ok := pages.Get(first, "turn:one"); ok || pages.bytes != maxResultBytes {
		t.Fatal("aggregate page budget was not enforced")
	}
	s.ForgetTurnResults("one")
	if got, ok := pages.Get(survivor, "turn:two"); !ok || got != text || pages.bytes != chunk || len(pages.ord) != 1 {
		t.Fatal("discarding a turn affected another owner's page")
	}
	for range maxPages {
		pages.Put("b", "shell")
	}
	if _, ok := pages.Get(survivor, "turn:two"); ok || pages.bytes != maxPages || len(pages.ord) != maxPages {
		t.Fatal("page count was not enforced")
	}
}

func TestStructuredTurnDataCanBePaged(t *testing.T) {
	s := &Server{maxChars: 50}
	data := map[string]any{"items": strings.Repeat("ø字", 100)}
	for _, answer := range []*mcp.CallToolResult{
		s.render(&graph.Node{}, &graph.Outcome{Data: data}),
		s.render(&graph.Node{}, &graph.Outcome{Text: "Summary", Data: data}),
		{StructuredContent: data},
	} {
		page := s.DeliverForTurn(answer, "one")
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
