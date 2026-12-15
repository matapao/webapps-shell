package gates

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

func TestInstanceRulesEndWithTheAllocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, mux, n := muxBefore(t, "http://127.0.0.1:9")
		file := filepath.Join(t.TempDir(), "rules")
		if err := s.LoadRules(file); err != nil {
			t.Fatal(err)
		}
		one, two := &graph.Origin{App: "provider", Instance: "one"}, &graph.Origin{App: "provider", Instance: "two"}
		for _, o := range []*graph.Origin{one, two} {
			if err := s.g.Allocate(n, o); err != nil {
				t.Fatal(err)
			}
		}
		for _, box := range []string{"outbox", "inbox"} {
			// Exercise both boxes without a service or an automatic inbox decision.
			hold := func(o *graph.Origin) *BoxItem {
				t.Helper()
				r, err := s.g.Plan(n, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Origin, r.Caller = o, "app:"+o.App
				r.BindCaller()
				h := s.boxes.newHeld(n.Name, "turn", r.Caller)
				return s.boxes.Hold(h, "waiting", box, r, TextResult("ok"), nil)
			}
			if _, err := s.boxes.AddRule(graph.Rule{Box: box, Node: "*", Decision: "allow", Manual: true}); err != nil {
				t.Fatal(err)
			}
			it := hold(one)
			if it.Status != "pending" || hold(&graph.Origin{App: one.App}).Status != "approved" {
				t.Fatalf("%s wildcard must apply to the default only", box)
			}
			if command(mux, one.App, "/boxes/"+it.ID+"/always", `{"scope":"tool"}`) != 200 ||
				hold(one).Status != "approved" || hold(two).Status != "pending" {
				t.Fatalf("%s permission was not specific to the instance", box)
			}
			if _, err := s.boxes.AddRule(graph.Rule{Box: box, Decision: "deny"}); err != nil || hold(one).Status != "rejected" {
				t.Fatalf("%s permission defeated a broad denial", box)
			}
		}
		disk, err := newBoxStore(nil)
		live := s.boxes.Rules()
		if err != nil || disk.LoadRules(file) != nil || len(disk.Rules()) != 4 || len(live) != 6 {
			t.Fatal("temporary and permanent rules were mixed")
		}
		i := slices.IndexFunc(live, func(r graph.Rule) bool { return r.Target != "" })
		if i < 0 || s.boxes.RemoveRule(live[i].ID) != nil || len(s.boxes.Rules()) != 5 {
			t.Fatal("could not remove an instance rule")
		}
		s.g.Release(n.Behind.Client, one.Identity())
		synctest.Wait()
		if len(s.boxes.Rules()) != 4 {
			t.Fatal("released instance kept its rules")
		}
	})
}

func TestEditedCallsKeepTheirInstance(t *testing.T) {
	s, mux, n, hits := localMux(t)
	c := *s.g.Client(n.Behind.Client)
	c.SharingRevision = func(string) string { return "grant" }
	if err := s.g.PutClient(&c); err != nil {
		t.Fatal(err)
	}
	start := func(id string) Held {
		t.Helper()
		o := &graph.Origin{App: "reader", Instance: id, Turn: "turn-" + id}
		if err := s.g.Allocate(n, o); err != nil {
			t.Fatal(err)
		}
		return startAs(t, s, n, o, "reader's rule")
	}
	a, b := start("a"), start("b")
	for _, box := range []string{"outbox", "inbox"} {
		it, ok := s.ItemOf(a.Waiting, "reader")
		other, _ := s.ItemOf(b.Waiting, "")
		var view struct{ Instance string }
		raw, _ := json.Marshal(it)
		if !ok || it.Box != box || json.Unmarshal(raw, &view) != nil || view.Instance != "a" || it.Request.Target == other.Request.Target {
			t.Fatalf("wrong %s instance", box)
		}
		path := "/boxes/" + it.ID + "/"
		if command(mux, "reader", path+"always", `{"scope":"tool"}`) != 403 ||
			command(mux, "reader", path+"approve", `{"instance":"b"}`) != 409 {
			t.Fatal("accepted a borrowed permission or a mismatched instance")
		}
		body := `{"instance":"a","arguments":{"key":"edited"}}`
		if box == "inbox" {
			body = `{"instance":"a","text":"edited"}`
		}
		if command(mux, "person", path+"approve", body) != 200 {
			t.Fatal("could not edit", box)
		}
		if after, _ := s.ItemOf(it.ID, "reader"); !after.Edited || after.Request.Target != it.Request.Target || after.Request.Origin.Instance != "a" {
			t.Fatal("edit switched instances")
		}
		a = s.boxes.Settle(a.ID)
	}
	if !a.Done || a.Owner != "turn-a" || textOf(a.Final) != "edited" || hits.Load() != 1 {
		t.Fatal("edited answer went to the wrong call")
	}
	other, _ := s.ItemOf(b.Waiting, "reader")
	if other.Status != "pending" || other.Request.Origin.Instance != "b" {
		t.Fatal("unrelated call affected")
	}
	s.g.Release(c.Name, other.Request.Origin.Identity())
	if approved, _ := s.boxes.Wait(b.Waiting); approved || hits.Load() != 1 ||
		command(mux, "reader", "/boxes/"+b.Waiting+"/approve", `{"arguments":{}}`) != 409 {
		t.Fatal("released call could still be approved or edited")
	}
}

func TestAppCannotSendDirectlyThroughInternalZone(t *testing.T) {
	e := newEnv(t, "none", "")
	n := e.app.g.Node("metrics_get")
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: n.Name}}
	_, h, _ := e.app.Dispatch(req, n, nil, &graph.Origin{App: "reader"}, "")
	if h == nil || len(e.rest.all()) != 0 || len(e.pending()) != 1 {
		t.Fatal("an app bypassed approvals")
	}
}
