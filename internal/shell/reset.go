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
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/jsonutil"
)

// Delete is an owner operation. Permission to edit on another device never
// includes deleting an installation. Read the whole confirmation before locking.
func (s *shell) deleteInstalled(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Context().Value(deviceKey{}) != nil || id == "shell" || !appID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Build   string `json:"build"`
		Confirm bool   `json:"confirm"`
	}
	versions := r.Header.Values("X-WebApps-Installation")
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if len(versions) != 1 || err != nil || jsonutil.DecodeCommand(raw, &body) != nil || !body.Confirm || body.Build == "" {
		http.Error(w, "confirm the app and version to delete", http.StatusBadRequest)
		return
	}
	err = s.deleteApp(id, versions[0], body.Build)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errDeleteCleanup):
		writeJSON(w, http.StatusAccepted, map[string]bool{"cleanupPending": true})
	case errors.Is(err, errTurnReplaced), errors.Is(err, errBusy):
		http.Error(w, "the app changed or is busy", http.StatusConflict)
	default:
		http.Error(w, "could not delete the app", http.StatusInternalServerError)
	}
}

// Take the same locks as a replacement. A new app with this id must never
// inherit the old browser origin, session, resources, permissions or history.
func (s *shell) deleteApp(id, installation, build string) error {
	if id == "shell" || !appID.MatchString(id) {
		return errTurnReplaced
	}
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	if s.storage != nil {
		s.storage.mu.Lock()
		defer s.storage.mu.Unlock()
	}
	revMu.Lock()
	defer revMu.Unlock()
	if err := checkDeletePaths(s.data, id); err != nil {
		return err
	}
	if err := recoverUpdate(s.data, id); err != nil {
		return err
	}
	m := metaOf(s.data, id)
	if _, ok := s.installed(id); !ok || m.Installation == "unavailable" || installation != m.Installation {
		return errTurnReplaced
	}
	access := s.appAccess(id)
	if access.build != build {
		return errTurnReplaced
	}
	if s.turns.inUseLocked(id) || !access.TryLock() {
		return errBusy
	}
	defer access.Unlock()
	st := s.state(id)
	st.mu.Lock()
	defer st.mu.Unlock()
	host := s.browserHost(id, m)
	retire := s.retirement(id, host)
	removed := false
	err := replaceAll(s.data, id, []string{"", "", "", ""}, func() error {
		if err := unseal(s.data, id); err != nil {
			return err
		}
		if err := setMeta(s.data, id, func(m *appMeta) { *m = appMeta{Installation: randID()} }); err != nil {
			return err
		}
		if err := retire(); err != nil {
			return err
		}
		if err := s.g.Replace("app:"+id, nil, nil); err != nil {
			return err
		}
		removed = true
		return nil
	})
	if err != nil && !errors.Is(err, errDeleteCleanup) {
		if removed {
			return errors.Join(err, s.reloadApp(id))
		}
		return err
	}
	access.build = randID()
	s.clearInstallation(id, host, st)
	return err
}

// sameSource says whether what comes from src comes from where the
// installed app came from (have): one catalogue's listing.
func sameSource(have, src *source) bool {
	return have != nil && src != nil && *have == *src
}

// errElsewhere: the command line replaces no app installed from elsewhere,
// whose data and permissions would go with it unseen.
var errElsewhere = errors.New("an app of that id is installed from elsewhere: replace it in WebApps (Add an app), which says what goes with it")

// Capture the old tools before a replacement or deletion changes the graph.
func (s *shell) retirement(id, host string) func() error {
	nodes := s.appNodes(id)
	return func() error {
		if err := s.retire(id, nodes); err != nil {
			return err
		}
		return s.wires.retire(host)
	}
}

// Revocation errors fail closed and roll back the application transaction.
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
func (s *shell) clearInstallation(id, host string, st *appState) {
	s.wires.Forget(host)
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
