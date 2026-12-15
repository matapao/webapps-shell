package graph

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPrivateResolvedTarget(t *testing.T) {
	plan := func(path, key string) *Request {
		t.Helper()
		t.Setenv("TEST_ENDPOINT", path)
		t.Setenv("TEST_ACCOUNT", key)
		g, err := Load("", []byte(`{"clients":{"server":{"kind":"mcp","url":"https://example.invalid/${TEST_ENDPOINT}","headers":{"X-Key":"${TEST_ACCOUNT}"}}},"nodes":{"work":{"behind":{"client":"server","call":{"tool":"work"}}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(g.Close)
		r, err := g.Plan(g.Node("work"), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), path) || strings.Contains(string(raw), key) {
			t.Fatal("the private configuration appeared in the request")
		}
		return r
	}
	first := plan("private-path-1", "private-account-1")
	for _, r := range []*Request{plan("private-path-2", "private-account-1"), plan("private-path-1", "private-account-2")} {
		if r.Line != first.Line || r.Target == first.Target || r.Digest == first.Digest {
			t.Fatal("different addresses or accounts shared a permission")
		}
	}
	if _, err := Load("", []byte(`{"clients":{"server":{"kind":"mcp","url":"https://example.invalid","headers":{"X-Account":"one","x-account":"two"}}}}`)); err == nil {
		t.Fatal("ambiguous account headers were accepted")
	}
}

func TestEffectMatchesRegistration(t *testing.T) {
	g, err := Load("", []byte(`{
	  "clients":{"api":{"kind":"http","base_url":"https://example.invalid"},"tools":{"kind":"mcp","url":"https://example.invalid"}},
	  "nodes":{
	    "save":{"annotations":{"readOnlyHint":true},"behind":{"client":"api","call":{"method":"POST"}}},
	    "read":{"behind":{"client":"api","call":{"method":"get"}}},
	    "head":{"behind":{"client":"api","call":{"method":"HEAD"}}},
	    "override":{"annotations":{"readOnlyHint":false},"behind":{"client":"api","call":{"method":"GET"}}},
	    "destructive":{"annotations":{"readOnlyHint":true,"destructiveHint":true},"behind":{"client":"api","call":{"method":"GET"}}},
	    "remote":{"annotations":{"readOnlyHint":true},"behind":{"client":"tools","call":{"tool":"read","method":"GET"}}}
	  }}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	for _, n := range g.Snapshot() {
		r, err := g.Plan(n, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := n.Name == "read" || n.Name == "head"
		if n.ReadOnly() != want || (r.Effect == "read") != want || n.Annotations["readOnlyHint"] != want {
			t.Fatalf("%s has readOnly=%v, effect=%s", n.Name, n.ReadOnly(), r.Effect)
		}
	}
}

func TestDeleteSelectorsSurviveDiscovery(t *testing.T) {
	const doc = `{"paths":{"/notes/{folder}":{
	  "parameters":[{"in":"path","name":"folder","schema":{"type":"string"}}],
	  "delete":{"operationId":"remove",
	    "parameters":[{"in":"query","name":"batch","required":true,"schema":{"type":"string"}}],
	    "requestBody":{"required":true,"content":{"application/json":{"schema":{
	      "type":"object","properties":{"selector":{"type":"string"},"body":{"type":"string"}},"required":["selector"]
	    }}}}}
	}}}`
	ops, err := fromOpenAPI(doc)
	if err != nil || len(ops) != 1 {
		t.Fatal(ops, err)
	}
	call := ops[0].Node.Behind.Call
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "DELETE" || r.URL.RequestURI() != "/notes/a%2Fb?batch=only" || r.Header.Get("Content-Type") != "application/json" || string(b) != `{"body":"field","selector":"one"}` {
			t.Errorf("unexpected deletion: %s %s %s", r.Method, r.URL.RequestURI(), b)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	h, err := (httpKind{}).Open(fixtureClient(t, fmt.Sprintf(`{"kind":"http","base_url":%q}`, server.URL)))
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"folder": "a/b", "batch": "only", "selector": "one", "body": "field"}
	p, err := h.Plan(call, args)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Send(t.Context(), p.Payload); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"selector", "batch", "folder"} {
		v := args[name]
		delete(args, name)
		if _, err := h.Plan(call, args); err == nil {
			t.Fatalf("missing %s accepted", name)
		}
		args[name] = v
	}
	if _, err := fromOpenAPI(strings.ReplaceAll(doc, "selector", "batch")); err == nil {
		t.Fatal("ambiguous query and body selector accepted")
	}
	if _, err := fromOpenAPI(strings.ReplaceAll(doc, "selector", "folder")); err == nil {
		t.Fatal("ambiguous path and body selector accepted")
	}
	bodyOnly := strings.ReplaceAll(doc, `"selector":{"type":"string"},`, "")
	ops, err = fromOpenAPI(strings.ReplaceAll(bodyOnly, "selector", "body"))
	if err != nil {
		t.Fatal(err)
	}
	delete(args, "selector")
	if p, err := h.Plan(ops[0].Node.Behind.Call, args); err != nil || p.Payload["body"] != `{"body":"field"}` {
		t.Fatalf("property named body lost its name: %+v %v", p, err)
	}
}

func TestSchemaExpansionIsBounded(t *testing.T) {
	var params []string
	for i := range 160 {
		params = append(params, fmt.Sprintf(`{"in":"query","name":"x%d","schema":{"$ref":"#/components/schemas/field"}}`, i))
	}
	doc := fmt.Sprintf(`{"components":{"schemas":{"field":{"type":"string","description":%q}}},"paths":{"/":{"get":{"parameters":[%s]}}}}`, strings.Repeat("a", 128<<10), strings.Join(params, ","))
	if _, err := fromOpenAPI(doc); err == nil || !strings.Contains(err.Error(), "schema expansion") {
		t.Fatal("repeated schema expansion was not bounded", err)
	}
}

func TestExportNamesBelongToOneNode(t *testing.T) {
	owner := map[string]*Node{"first": {Attach: &Attach{
		Prompt: &AttachedPrompt{}, UI: &AttachedUI{}, Skill: &AttachedSkill{Name: "topic", Files: map[string]string{"leaf": "a"}},
		Resources: []*AttachedResource{{Name: "Guide page"}, {Name: "details", URI: "demo://shared"}},
	}}}
	attachments := []*Attach{{Prompt: &AttachedPrompt{Name: "first"}}, {Skill: &AttachedSkill{Name: "topic"}}}
	for _, uri := range []string{"demo://shared", "webapps://node/first", "webapps://node/first/guide-page", "ui://webapps/first", "skill://topic/leaf"} {
		attachments = append(attachments, &Attach{Resources: []*AttachedResource{{URI: uri}}})
	}
	for _, a := range attachments {
		other := map[string]*Node{"second": {Attach: a}}
		for _, reverse := range []bool{false, true} {
			first, second := owner, other
			if reverse {
				first, second = second, first
			}
			g, err := Load("", []byte("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if err := g.Replace("app:one", nil, first); err != nil {
				t.Fatal(err)
			}
			before := g.Snapshot()[0]
			if g.ValidateReplacement("app:two", nil, second) == nil || g.Replace("app:two", nil, second) == nil {
				t.Fatalf("duplicate reservation accepted: %+v", a)
			}
			if err := g.Replace("app:two", nil, nil); err != nil || g.Count() != 1 || g.Node(before.Name) != before {
				t.Fatal("a failed registration changed the owner")
			}
			if err := g.Replace("app:one", nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := g.Replace("app:two", nil, second); err != nil {
				t.Fatal("reservation outlived the node", err)
			}
		}
	}
	if _, err := Load("", []byte(`{"nodes":{"a":{"attach":{"skill":{"name":"docs","files":{"/SKILL.md":"override"}}}}}}`)); err == nil {
		t.Fatal("duplicate generated skill resource accepted")
	}
	g, err := Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Replace("app:copy", nil, map[string]*Node{"copy_private": {LocalName: "graph_result"}}); err == nil {
		t.Fatal("copied node shadowed the turn's paging tool")
	}
}

func TestUniqueExpansionFrequency(t *testing.T) {
	g, err := Load("", []byte(`{"nodes":{"alpha":{"description":"item items"},"beta":{"description":"item one"},"gamma":{"description":"not present"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	hits, count := g.Find("item", 5)
	// Same document lengths, two unique matches, one contains both terms.
	idf := math.Log(1 + 1.5/2.5)
	if count != 2 || hits[0].Name != "alpha" || hits[0].Score <= hits[1].Score || math.Abs(hits[1].Score-idf) > 1e-9 {
		t.Fatalf("overlapping terms distorted document frequency: %+v", hits)
	}
}

func TestSessionRetiredWithClient(t *testing.T) {
	svc := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	svc.AddTool(&mcp.Tool{Name: "lookup", InputSchema: obj()}, nil)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return svc }, nil)
	var deletes atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deletes.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	defer up.Close()
	g, err := Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	c := fixtureClient(t, fmt.Sprintf(`{"kind":"mcp","url":%q}`, up.URL))
	c.Name = "demo.api"
	clients := map[string]*Client{c.Name: c}
	nodes := map[string]*Node{"catalogue": {Behind: &Behind{Client: c.Name, Discover: json.RawMessage("{}")}}}
	for i, change := range []string{"replace", "put", "remove", "close"} {
		if err := g.Replace("app:demo", clients, nodes); err != nil {
			t.Fatal(err)
		}
		r, err := g.Plan(g.Node("catalogue"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.SendContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if g.Replace("app:demo", clients, map[string]*Node{"bad": nil}) == nil || !r.Current() {
			t.Fatal("failed validation retired the live client")
		}
		switch change {
		case "replace":
			err = g.Replace("app:demo", clients, nodes)
		case "put":
			err = g.PutClient(c)
		case "remove":
			g.RemoveClient(c.Name)
		case "close":
			g.Close()
			if err := g.Commit(g.Node("catalogue"), nil); err == nil {
				t.Fatal("published a discovery after shutdown")
			}
			if _, err := g.PutNode("new", &Node{}, ""); err == nil {
				t.Fatal("published a node after shutdown")
			}
		}
		if err != nil || r.Current() || int(deletes.Load()) != i+1 {
			t.Fatalf("%s: %v, deletes=%d", change, err, deletes.Load())
		}
		if _, err := r.SendContext(t.Context()); err == nil {
			t.Fatal("withdrawn client reconnected")
		}
	}
}

func TestWithdrawalCancelsExistingCall(t *testing.T) {
	sent, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(sent)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	g, err := Load("", []byte(fmt.Sprintf(`{"clients":{"api":{"kind":"http","base_url":%q}},"nodes":{"read":{"behind":{"client":"api","call":{"method":"GET"}}}}}`, server.URL)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.Plan(g.Node("read"), nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.SendContext(t.Context())
		done <- err
	}()
	select {
	case <-sent:
	case <-time.After(10 * time.Second):
		t.Fatal("service never reached")
	}
	g.RemoveClient("api")
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("withdrawn call succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("service call was not cancelled")
	}
}
