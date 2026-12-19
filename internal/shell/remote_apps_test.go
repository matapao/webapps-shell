package shell

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// The Settings page listens once. A refreshed choice is not a new grant.
func TestRemoteAppChoices(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	rm.joined, rm.conf.Zone = true, "example.invalid"
	rm.assistants["chat"] = &Assistant{ID: "chat", Version: 1, Approved: true}
	next := stream(t, http.DefaultClient, e.base+"/shell/remote/events", map[string]string{"Authorization": "Bearer " + e.token})
	check := func(manage []string, ids ...string) {
		t.Helper()
		var view struct {
			AI         bool
			Apps       []remoteApp
			Assistants []Assistant
		}
		if err := json.Unmarshal([]byte(next()), &view); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, app := range view.Apps {
			got = append(got, app.ID)
			if app.Installation != metaOf(e.data, app.ID).Installation {
				t.Fatal("stale installation")
			}
		}
		if !view.AI || !slices.Equal(got, ids) || len(view.Assistants) != 1 || !slices.Equal(view.Assistants[0].Manage, manage) {
			t.Fatalf("expected choices %v and grants %v, got %v and %v", ids, manage, got, view.Assistants)
		}
	}
	check(nil, "demo")
	create := func() {
		t.Helper()
		if res, _ := e.do("POST", "/shell/apps/new", `{"name":"Notes"}`, nil); res.StatusCode != 200 {
			t.Fatalf("new app: %d", res.StatusCode)
		}
	}
	create()
	check(nil, "demo", "notes")
	if res, _ := e.do("POST", "/shell/remote/assistants/chat/apps", `{"version":1,"manage":["notes"]}`, nil); res.StatusCode != 200 {
		t.Fatalf("grant: %d", res.StatusCode)
	}
	check([]string{"notes"}, "demo", "notes")
	if res, _ := e.do("POST", "/shell/apps/notes/copy", "{}", nil); res.StatusCode != 200 {
		t.Fatalf("copy: %d", res.StatusCode)
	}
	check([]string{"notes"}, "demo", "notes", "notes-copy")
	if err := e.s.resetApp("notes"); err != nil {
		t.Fatal(err)
	}
	check(nil, "demo", "notes-copy")
	create()
	check(nil, "demo", "notes", "notes-copy")
}
