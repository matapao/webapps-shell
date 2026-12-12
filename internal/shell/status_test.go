package shell

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// put adds a turn of app to the shell's, as Start would, ended or not.
func put(e *shellEnv, id, app, makes string, ended time.Time, failed bool) {
	t := &turn{ID: id, spec: turnSpec{App: app, Make: makes}, Started: ended.Add(-time.Minute), Ended: ended, failed: failed}
	t.cond = sync.NewCond(&t.mu)
	ts := e.s.turns
	ts.mu.Lock()
	ts.byID[id] = t
	ts.order = append(ts.order, id)
	ts.mu.Unlock()
}

func statusOf(t *testing.T, e *shellEnv) *appStatus {
	t.Helper()
	res, b := e.do("GET", "/shell/apps", "", nil)
	if res.StatusCode != 200 {
		t.Fatalf("apps: %d %s", res.StatusCode, b)
	}
	var got struct {
		Apps []struct {
			ID     string     `json:"id"`
			Status *appStatus `json:"status"`
		} `json:"apps"`
	}
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatal(err)
	}
	for _, a := range got.Apps {
		if a.ID == "demo" {
			return a.Status
		}
	}
	t.Fatalf("no demo in %s", b)
	return nil
}

func TestAppStatus(t *testing.T) {
	e := newShell(t)
	if st := statusOf(t, e); st != nil {
		t.Fatalf("nothing happened, yet: %+v", st)
	}

	// A turn that works: working, and nothing else.
	put(e, "t1", "demo", "", time.Time{}, false)
	if st := statusOf(t, e); st == nil || st.Working != 1 || st.Done || st.Failed {
		t.Fatalf("working: %+v", st)
	}

	// It failed: the last turn's end shows, until the person opens the app.
	e.s.turns.mu.Lock()
	e.s.turns.byID["t1"].Ended, e.s.turns.byID["t1"].failed = time.Now(), true
	e.s.turns.mu.Unlock()
	if st := statusOf(t, e); st == nil || st.Working != 0 || !st.Failed || st.Done {
		t.Fatalf("failed: %+v", st)
	}
	if res, b := e.do("POST", "/shell/apps/demo/seen", "", nil); res.StatusCode != 204 {
		t.Fatalf("seen: %d %s", res.StatusCode, b)
	}
	if st := statusOf(t, e); st != nil {
		t.Fatalf("seen, yet: %+v", st)
	}

	// A maker's turn counts for the app it makes; one that ended well since is done.
	put(e, "t2", "shell", "demo", time.Now().Add(time.Second), false)
	if st := statusOf(t, e); st == nil || !st.Done || st.Failed {
		t.Fatalf("done: %+v", st)
	}

	// The person's own ones only, and only installed apps are seen.
	if res, _ := e.do("POST", "/shell/apps/none/seen", "", nil); res.StatusCode != 404 {
		t.Fatalf("no such app seen: %d", res.StatusCode)
	}
	if st := e.s.turns.status(map[string]int{"demo": 2}, e.s.seenAt)["demo"]; st.Waiting != 2 || !st.Done {
		t.Fatalf("waiting: %+v", st)
	}
}
