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
	"fmt"
	"maps"
	"os"
	"path/filepath"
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

// fromHere says whether the command line may install what comes from src
// (nil: a folder here) in place of the app id: an app from elsewhere is
// replaced only by what comes after it there, or in WebApps.
func fromHere(data, id string, src *source) error {
	if _, err := readApp(appDir(data, id)); err != nil {
		return nil //nolint:nilerr // nothing installed under the id: nothing replaced
	}
	have := metaOf(data, id).Source
	if have == nil && src == nil || sameSource(have, src) {
		return nil
	}
	return errElsewhere
}

// resetApp forgets everything of the installed app id, its files too: the
// install that follows puts the new one's in their place.
func (s *shell) resetApp(id string) error {
	if !appID.MatchString(id) {
		return fmt.Errorf("no app %q", id)
	}
	// What its rules name: its clients, and the nodes it brought.
	prefix := id + "."
	nodes := map[string]bool{}
	for _, name := range s.g.Names() {
		if n := s.g.Node(name); n != nil && s.g.AppOf(n) == id {
			nodes[name] = true
		}
	}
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
	if err := s.g.Replace("app:"+id, nil, nil); err != nil { // what its app.json placed
		return err
	}
	if s.remote != nil {
		if err := s.remote.forgetApp(id); err != nil {
			return err
		}
	}
	if s.storage != nil {
		s.storage.forget(id)
	}
	s.smu.Lock()
	delete(s.states, id)
	s.smu.Unlock()
	for _, p := range []string{
		appDir(s.data, id),
		filepath.Join(s.data, "state", id+".json"),
		filepath.Join(s.data, "folders", id),
		revDir(s.data, id),
		sealFile(s.data, id),
	} {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return setMeta(s.data, id, func(m *appMeta) { *m = appMeta{} })
}

// ForgetApp removes app's own connections (their keys and sign-in with
// them), and app from those of others it was let use.
func (r *registry) ForgetApp(app string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(r.conns)) {
		c := r.conns[key]
		switch {
		case c.App == app:
			errs = append(errs, r.commit(key, nil, true))
		case slices.Contains(c.Apps, app):
			next := *c
			next.Apps = slices.DeleteFunc(slices.Clone(c.Apps), func(a string) bool { return a == app })
			next.Revision++
			errs = append(errs, r.commit(key, &next, false))
		}
	}
	return errors.Join(errs...)
}

// forgetApp takes the app from the devices it was given to, and closes their
// connections, so none reaches the app that comes in its place unless it
// reaches every app.
func (rm *remote) forgetApp(id string) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	had := map[string]bool{}
	for _, d := range rm.devices {
		_, key := d.Keys[id]
		if i := slices.Index(d.Apps, id); i >= 0 {
			d.Apps = slices.Delete(d.Apps, i, i+1)
			had[d.ID] = true
		}
		if key {
			delete(d.Keys, id)
			had[d.ID] = true
		}
	}
	if len(had) == 0 {
		return nil
	}
	rm.closeLocked(func(d *Device) bool { return had[d.ID] })
	return rm.saveLocked()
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
