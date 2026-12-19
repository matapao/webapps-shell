package shell

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Windows updates an app package only while none of its programs runs, and
// closing the window leaves the shell running. A packaged shell therefore ends
// by itself once nobody uses it. The next opening starts the version there is.
const (
	restCheck = 30 * time.Second
	restAfter = 5 * time.Minute
	// A tab in another browser doesn't say when it closes, and asks nothing
	// while it is hidden.
	restAfterTab = 24 * time.Hour
)

// usage is who has used this shell's local address, and when.
type usage struct {
	mu     sync.Mutex
	open   int       // requests being answered: a stream or a socket is one for as long as it lasts
	asked  time.Time // when the last one came
	window time.Time // when the dedicated window was last seen open, or the shell started
	tab    bool      // something other than that window has used it
}

func (u *usage) counted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.open++
		u.asked = time.Now()
		u.mu.Unlock()
		defer func() {
			u.mu.Lock()
			u.open--
			u.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (u *usage) byTab() {
	u.mu.Lock()
	u.tab = true
	u.mu.Unlock()
}

// unused says whether nothing has used this shell for long enough.
func (u *usage) unused(now time.Time, window bool) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if window {
		u.window = now
	}
	// What still asks once the window is gone is something else.
	if u.asked.Sub(u.window) > 2*restCheck {
		u.tab = true
	}
	last, wait := u.window, restAfter
	if u.tab {
		wait = restAfterTab
		if u.asked.After(last) {
			last = u.asked
		}
	}
	return !window && u.open == 0 && now.Sub(last) >= wait
}

// rests says whether this shell may end now: nothing uses it, no device or
// chat can reach it and no call waits. No turn starts once it has said so.
func (s *shell) rests(now time.Time) bool {
	return s.usage.unused(now, windowOpen(s.data)) && !s.remote.reachable() && len(s.srv.Waiting()) == 0 && s.closeTurns()
}

func (s *shell) restWhenUnused(ctx context.Context) {
	tick := time.NewTicker(restCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if s.rests(time.Now()) {
				slog.Info("Nobody uses WebApps, so it closes until it is opened again")
				s.stepDown()
				return
			}
		}
	}
}

// windowOpen says whether a dedicated window has a profile in the data folder
// open. On Windows the browser keeps this file only for as long as it runs.
func windowOpen(data string) bool {
	entries, err := os.ReadDir(data)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "window-") && exists(filepath.Join(data, e.Name(), "lockfile")) {
			return true
		}
	}
	return false
}

// reachable says whether a device or an AI chat can reach this shell.
func (rm *remote) reachable() bool {
	if rm == nil {
		return false
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return rm.direct || rm.joined && !rm.off
}
