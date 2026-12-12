package shell

import (
	"encoding/json"
	"testing"
)

// The person's saved views: saved by a name (again by the same name, in its
// place), listed in the order saved, removed; only views of apps, and only by
// the person.
func TestViews(t *testing.T) {
	e := newShell(t)
	list := func() []savedView {
		t.Helper()
		res, b := e.do("GET", "/shell/views", "", nil)
		var v struct{ Views []savedView }
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &v) != nil || v.Views == nil {
			t.Fatalf("the views: %d %s", res.StatusCode, b)
		}
		return v.Views
	}
	if len(list()) != 0 {
		t.Fatal("views before any was saved")
	}
	for _, bad := range []string{`{"name":"x","view":"settings"}`, `{"name":"  ","view":"app=demo"}`,
		`{"name":"x","view":"app=<b>"}`, `{"name":"x","view":"javascript:alert(1)"}`, `{"name":"x"}`} {
		if res, _ := e.do("POST", "/shell/views", bad, nil); res.StatusCode != 400 {
			t.Fatalf("saving %s: %d", bad, res.StatusCode)
		}
	}
	if res, _ := e.do("POST", "/shell/views", `{"name":"Work","view":"app=demo"}`, e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app saving a view: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", "/shell/views", `{"name":"  Work   desk ","view":"split=cols&p=demo,other&s=50,50"}`, nil); res.StatusCode != 200 {
		t.Fatalf("saving: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", "/shell/views", `{"name":"Kitchen","view":"app=demo"}`, nil); res.StatusCode != 200 {
		t.Fatalf("saving another: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", "/shell/views", `{"name":"work DESK","view":"split=rows&p=demo,other&s=50,50"}`, nil); res.StatusCode != 200 {
		t.Fatalf("saving again by its name: %d", res.StatusCode)
	}
	vs := list()
	if len(vs) != 2 || vs[0].Name != "work DESK" || vs[0].View != "split=rows&p=demo,other&s=50,50" || vs[1].Name != "Kitchen" || vs[0].ID == vs[1].ID {
		t.Fatalf("the views: %+v", vs)
	}
	if res, _ := e.do("DELETE", "/shell/views/"+vs[0].ID, "", nil); res.StatusCode != 204 {
		t.Fatalf("removing: %d", res.StatusCode)
	}
	if res, _ := e.do("DELETE", "/shell/views/"+vs[0].ID, "", nil); res.StatusCode != 404 {
		t.Fatalf("removing again: %d", res.StatusCode)
	}
	if vs := list(); len(vs) != 1 || vs[0].Name != "Kitchen" {
		t.Fatalf("after removing: %+v", vs)
	}
}
