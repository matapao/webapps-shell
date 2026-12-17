package shell

// An app replaced by one from elsewhere starts over: the new one has the old
// one's id and nothing else of it. Its data, folders, versions and seal go;
// so do its connections (with their keys and sign-in), the person's word that
// other apps may use them or that it may use theirs, its rules in the outbox
// and inbox, and the devices it was given to. What it left waiting for the
// person is refused and stays the person's alone. Where an app comes from is
// its source (catalogue.go): a catalogue's listing; a file says nothing of
// where it came from, so it is always a new one; a folder here is the
// person's own.

import (
	"errors"
	"slices"
	"strings"

	"github.com/matapao/webapps-shell/internal/graph"
)

// sameSource says whether what comes from src comes from where the
// installed app came from (have): one catalogue's listing.
func sameSource(have, src *source) bool {
	return have != nil && src != nil && *have == *src
}

// errElsewhere: the command line replaces no app installed from elsewhere,
// whose data and permissions would go with it unseen.
var errElsewhere = errors.New("an app of that id is installed from elsewhere: replace it in WebApps (Add an app), which says what goes with it")

// retire runs only after the new app has passed validation and its files,
// revision and seal have been staged for commit. Revocation errors fail
// closed and roll back the application transaction.
func (s *shell) retire(id string, nodes map[string]bool) error {
	if s.remote != nil {
		if err := s.remote.forgetApp(id); err != nil {
			return err
		}
	} else if s.remoteUnavailable {
		return errors.New("device permissions unavailable")
	}
	// What its rules name: its clients, and the nodes it brought.
	prefix := id + "."
	if err := s.srv.ForgetApp(id, func(r graph.Rule) bool {
		return strings.HasPrefix(r.Client, prefix) || nodes[r.Node]
	}); err != nil {
		return err
	}
	if s.registry != nil {
		if err := s.registry.ForgetApp(id); err != nil {
			return err
		}
	}
	return nil
}

// The caller holds the turn and document locks.
func (s *shell) clearInstallation(id string, st *appState) {
	st.retired = true
	s.resources.Retire(id, nil)
	s.smu.Lock()
	delete(s.states, id)
	s.smu.Unlock()
	if s.storage != nil {
		s.storage.forget(id)
	}
	if s.rooms != nil {
		s.rooms.Forget(id)
	}
	s.turns.order = slices.DeleteFunc(s.turns.order, func(key string) bool {
		t := s.turns.byID[key]
		if t == nil {
			return true
		}
		if t.spec.App != id && t.spec.Make != id {
			return false
		}
		delete(s.turns.byID, key)
		return true
	})
	s.seenMu.Lock()
	delete(s.seen, id)
	s.seenMu.Unlock()
	s.amu.Lock()
	s.activities = slices.DeleteFunc(s.activities, func(a activity) bool { return a.App == id || a.Folder == makeFolder(id) })
	s.amu.Unlock()
}

func (ts *turns) inUseLocked(id string) bool {
	for _, t := range ts.byID {
		if (t.spec.App == id || t.spec.Make == id) && !t.ended() {
			return true
		}
	}
	return false
}

// ForgetApp removes app's own connections (their keys and sign-in with
// them), and app from those of others it was let use.
func (r *registry) ForgetApp(app string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.conns) == 0 && !r.retrying {
		return nil
	}
	before := r.conns
	next := make(map[string]*connection, len(before))
	changed := false
	for key, c := range before {
		if c.App == app {
			changed = true
			continue
		}
		if c.Grants[app] == "" {
			next[key] = c
			continue
		}
		copy := *c
		changed = true
		copy.Apps = slices.DeleteFunc(slices.Clone(c.Apps), func(a string) bool { return a == app })
		copy.Revision++
		copy.setGrants(c.Grants)
		next[key] = &copy
	}
	if !changed && !r.retrying {
		return nil
	}
	r.conns = next
	if err := r.save(); err != nil {
		r.conns = before
		return err
	}
	for key, old := range before {
		if next[key] == old {
			continue
		}
		r.cancelSignIn(key)
		if c := next[key]; c == nil {
			if err := r.g.Replace(key, nil, nil); err != nil {
				return err
			}
		} else {
			r.publish(c, old)
		}
	}
	return nil
}

func (s *shell) appNodes(app string) map[string]bool {
	nodes := map[string]bool{}
	for _, n := range s.g.Snapshot() {
		if s.g.AppOf(n) == app {
			nodes[n.Name] = true
		}
	}
	return nodes
}

// forget stops keeping the app: what was waiting to be kept isn't.
func (st *storage) forget(id string) {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	if t := st.timers[id]; t != nil {
		t.Stop()
	}
	delete(st.timers, id)
	delete(st.last, id)
}
