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

func TestRejectAmbiguousViews(t *testing.T) {
	e := newShell(t)
	for _, v := range []string{"app=demo&split=cols&p=demo,other", "app=demo&chat", "app=demo&app=other", "app=%GG", "split=cols", "split=grid&p=demo,demo", "split=cols&p=demo,", "split=cols&p=a,b,c,d,e", "split=main&p=a,b&s=20,10", "split=cols&p=a,b&s=0,100"} {
		b, _ := json.Marshal(savedView{Name: "test", View: v})
		if res, _ := e.do("POST", "/shell/views", string(b), nil); res.StatusCode != 400 {
			t.Errorf("invalid view %s returned %d", v, res.StatusCode)
		}
	}
}

func TestViewDimensions(t *testing.T) {
	for _, s := range []string{"app=demo", "split=cols&p=demo,:make=demo", "split=rows&p=a,b,c&s=33.3,33.3,33.3", "split=grid&p=a,b,c,d&s=10,90", "split=main&p=a,b&s=62,100"} {
		if apps, _ := viewApps(s); len(apps) == 0 {
			t.Errorf("rejected %s", s)
		}
	}
	for _, s := range []string{"app=shell", "split=grid&p=a,b&s=5,90", "split=cols&p=a,b&s=50,49", "split=cols&p=a,b&s=50,NaN", "split=main&p=a,b&s=92,100", "split=cols&p=a,b&p=b,c", "split=cols&p=a,b&s=40,60&other=1"} {
		if apps, _ := viewApps(s); len(apps) > 0 {
			t.Errorf("accepted %s", s)
		}
	}
}
