package shell

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The packaged WebApps takes over the installer's data folder whole, once
// nothing uses it, and never over data of its own.
func TestMoveData(t *testing.T) {
	const addr = "127.0.0.1:1" // nothing answers there
	folders := func(t *testing.T) (string, string) {
		t.Helper()
		root := t.TempDir()
		old, data := filepath.Join(root, "old"), filepath.Join(root, "new")
		backupWrite(t, filepath.Join(old, "apps", "demo", "index.html"), "mine")
		backupWrite(t, filepath.Join(old, "token"), strings.Repeat("0", 32))
		return old, data
	}
	stays := func(t *testing.T, old string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(old, "apps", "demo", "index.html")) //nolint:gosec // G304: a file this test made in its own temporary folder
		if err != nil || string(b) != "mine" {
			t.Fatalf("the old data changed: %q, %v", b, err)
		}
	}
	t.Run("moves all of it", func(t *testing.T) {
		old, data := folders(t)
		if err := os.Mkdir(data, 0700); err != nil { // an empty folder is no data
			t.Fatal(err)
		}
		if err := moveData(t.Context(), addr, old, data); err != nil {
			t.Fatal(err)
		}
		stays(t, data)
		if exists(old) || !exists(filepath.Join(data, "token")) {
			t.Fatal("part of it was left")
		}
		if err := moveData(t.Context(), addr, old, data); err != nil {
			t.Fatalf("the next opening: %v", err)
		}
	})
	t.Run("not over other data", func(t *testing.T) {
		old, data := folders(t)
		backupWrite(t, filepath.Join(data, "name"), "Mine")
		if err := moveData(t.Context(), addr, old, data); err != nil {
			t.Fatal(err)
		}
		stays(t, old)
		if exists(filepath.Join(data, "apps")) {
			t.Fatal("mixed two folders")
		}
	})
	t.Run("nothing to move", func(t *testing.T) {
		root := t.TempDir()
		if err := moveData(t.Context(), addr, filepath.Join(root, "old"), filepath.Join(root, "new")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("not under an open window", func(t *testing.T) {
		old, data := folders(t)
		backupWrite(t, filepath.Join(old, "window-edge-1", "lockfile"), "")
		if err := moveData(t.Context(), addr, old, data); !errors.Is(err, errMoveBusy) {
			t.Fatalf("got %v", err)
		}
		stays(t, old)
	})
	t.Run("not under a shell at another address", func(t *testing.T) {
		old, data := folders(t)
		held, err := lockProfile(old)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Close() }()
		if err := moveData(t.Context(), addr, old, data); !errors.Is(err, errMoveBusy) {
			t.Fatalf("got %v", err)
		}
		stays(t, old)
	})
}

// A file still open in the folder delays the move, and doesn't end it.
func TestMoveWaitsForOpenFiles(t *testing.T) {
	tries := 0
	if err := whenFree(t.Context(), func() error {
		if tries++; tries < 3 {
			return os.ErrPermission
		}
		return nil
	}); err != nil || tries != 3 {
		t.Fatalf("after %d tries: %v", tries, err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := whenFree(ended, func() error { return os.ErrPermission }); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("it doesn't say why: %v", err)
	}
}

// A running shell steps down for the move, but not while a turn works.
func TestMoveDataAsksTheRunningShell(t *testing.T) {
	e := newShell(t)
	e.s.token = strings.Repeat("0", 32)
	backupWrite(t, filepath.Join(e.data, "token"), e.s.token)
	held, err := lockProfile(e.data)
	if err != nil {
		t.Fatal(err)
	}
	e.s.stepDown = func() { _ = held.Close() }
	e.s.turns.mu.Lock()
	e.s.turns.byID["turn-working"] = &turn{ID: "turn-working"}
	e.s.turns.mu.Unlock()
	data := filepath.Join(t.TempDir(), "new")
	if err := moveData(t.Context(), e.s.addr, e.data, data); !errors.Is(err, errMoveBusy) || exists(data) {
		t.Fatalf("moved from under a turn: %v", err)
	}
	if f, err := lockProfile(e.data); err == nil {
		_ = f.Close()
		t.Fatal("the shell stepped down under a turn")
	}
	e.s.turns.mu.Lock()
	delete(e.s.turns.byID, "turn-working")
	e.s.turns.mu.Unlock()
	if err := moveData(t.Context(), e.s.addr, e.data, data); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(data, "apps")) || exists(e.data) {
		t.Fatal("it stepped down, but its data didn't move")
	}
}

// A packaged shell ends once nobody has used it for a while, so that Windows
// can update it, and never under a window, a tab, a request, a turn or a call.
func TestRestsOnceUnused(t *testing.T) {
	start := time.Now()
	later := start.Add
	t.Run("the dedicated window", func(t *testing.T) {
		u := usage{window: start}
		if u.unused(later(time.Minute), false) || u.unused(later(time.Hour), true) || u.unused(later(time.Hour+time.Minute), false) {
			t.Fatal("ended under the window, or just after it")
		}
		if !u.unused(later(time.Hour+restAfter), false) {
			t.Fatal("stayed after the window closed")
		}
	})
	t.Run("a tab", func(t *testing.T) {
		for name, u := range map[string]*usage{
			"the launcher opened": {window: start, asked: later(time.Second), tab: true},
			"opened by hand":      {window: start, asked: later(time.Hour)},
		} {
			if u.unused(u.asked.Add(time.Hour), false) {
				t.Errorf("%s: ended while it may be hidden", name)
			}
			if !u.unused(u.asked.Add(restAfterTab), false) {
				t.Errorf("%s: stayed for good", name)
			}
		}
	})
	t.Run("a request", func(t *testing.T) {
		u := usage{window: start}
		h := u.counted(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			if u.unused(later(48*time.Hour), false) {
				t.Error("ended under a request")
			}
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
		if !u.unused(later(48*time.Hour), false) {
			t.Error("stayed after it was answered")
		}
	})
	t.Run("the shell", func(t *testing.T) {
		e := newShell(t)
		unused := func() time.Time {
			e.s.usage = usage{window: start}
			return later(48 * time.Hour)
		}
		e.s.turns.mu.Lock()
		e.s.turns.byID["turn-working"] = &turn{ID: "turn-working"}
		e.s.turns.mu.Unlock()
		if e.s.rests(unused()) {
			t.Fatal("ended under a turn")
		}
		e.s.turns.mu.Lock()
		delete(e.s.turns.byID, "turn-working")
		e.s.turns.mu.Unlock()
		lock := filepath.Join(e.data, "window-edge-1", "lockfile")
		backupWrite(t, lock, "")
		if e.s.rests(unused()) {
			t.Fatal("ended under its window")
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		e.s.remote = &remote{direct: true}
		if e.s.rests(unused()) {
			t.Fatal("ended while a device can reach it")
		}
		e.s.remote = &remote{joined: true, off: true}
		if !e.s.rests(unused()) {
			t.Fatal("stayed though nobody uses it")
		}
		e.s.remote = nil
	})
}
