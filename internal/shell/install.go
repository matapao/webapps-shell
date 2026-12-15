package shell

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/matapao/webapps-shell/internal/graph"
)

// Encoding/json accepts case variants and repeated fields. The installer,
// review and runtime must all select exactly the same identity.
func manifestIdentity(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("app.json must be an object")
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("invalid manifest field")
		}
		for _, key := range []string{"id", "version"} {
			if strings.EqualFold(name, key) {
				if seen[key] || name != key {
					return fmt.Errorf("ambiguous app.json field %q", key)
				}
				seen[key] = true
			}
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return err
		}
	}
	return nil
}

type installation struct {
	live   *shell // with the turns lock held
	kind   string
	origin *source
	id     string
	check  func(AppInfo) error
}

func (p installation) continuous(m appMeta) bool {
	if m.Source != nil || p.origin != nil {
		return sameSource(m.Source, p.origin)
	}
	// A file conveys no proof of continuity. Legacy unlabelled installations
	// are ambiguous too, so they can only be replaced after review.
	return p.kind != "file" && m.Kind == p.kind
}

func baseGraph(file string) ([]byte, error) {
	if file == "" {
		return []byte(`{"name":"webapps-shell"}`), nil
	}
	return os.ReadFile(file) //nolint:gosec // the graph file explicitly selected on the command line
}

// Install installs a local folder while the profile is offline.
func Install(data, src string) (AppInfo, error) { return installFolder(data, src, nil) }

func installFolder(data, src string, check func(AppInfo) error) (AppInfo, error) {
	lock, err := lockProfile(data)
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = lock.Close() }()
	return installChecked(data, src, nil, check)
}

func installChecked(data, src string, origin *source, check func(AppInfo) error) (AppInfo, error) {
	kind := "folder"
	if origin != nil {
		kind = "catalogue"
	}
	return (installation{kind: kind, origin: origin, check: check}).install(data, src)
}

// Build a temporary graph from this profile. No discovery runs and no
// connection is made while checking an offline install.
func validateOffline(data string, app AppInfo, base []byte) error {
	if base == nil {
		base = []byte("{}")
	}
	g, err := graph.Load("", base)
	if err != nil {
		return err
	}
	defer g.Close()
	if err := validateOfflineConnections(data, g); err != nil {
		return err
	}
	s := &shell{g: g, data: data}
	for _, other := range s.Apps() {
		if other.ID != app.ID && other.Graph != nil && !s.changed(other.ID, "") {
			if err := s.placeApp(other); err != nil {
				return err
			}
		}
	}
	return s.validateAppGraph(app)
}

func (p installation) install(data, src string) (AppInfo, error) {
	app, err := readApp(src)
	if err != nil {
		return app, err
	}
	id := app.ID
	if p.id != "" && id != p.id || p.origin != nil && p.origin.ID != "" && p.origin.ID != id {
		return app, errors.New("package identity differs from the listing")
	}
	if app.Editable != nil && !*app.Editable && !numericVersion(app.Version) {
		return app, errors.New("a maker-locked app needs a numeric version")
	}
	dest := appDir(data, id)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return app, err
	}
	if p.live != nil && p.live.storage != nil {
		// Storage takes this lock before consulting Git as well.
		p.live.storage.mu.Lock()
		defer p.live.storage.mu.Unlock()
	}
	revMu.Lock()
	defer revMu.Unlock()
	if err := recoverUpdate(data, id); err != nil {
		return app, err
	}
	m := metaOf(data, id)
	shippedUpdate := p.kind == "shipped" && m.Kind == "shipped" && m.Maker && m.Source == nil
	if err := replaceable(data, id, p.origin); err != nil && !shippedUpdate {
		return app, err
	}
	if m.Maker && !makerUpdate(data, app, m) {
		return app, errMakerLocked
	}
	exists, err := existsForSwap(dest)
	if err != nil {
		return app, err
	}
	if !exists {
		if err := unusedApp(data, id, m); err != nil {
			return app, err
		}
	} else if have, e := readApp(dest); e != nil || have.ID != id {
		return app, errElsewhere
	}
	inPlace := same(src, dest)
	reset := exists && !inPlace && !p.continuous(m)
	// An app kept before WebApps recorded where its apps came from: the one
	// shipped with the program starts it over, as the shell starts and
	// nothing of it runs yet.
	startOver := reset && p.kind == "shipped" && p.live == nil && m == (appMeta{})
	if reset && !startOver && (p.live == nil || (p.kind == "folder" && m.Kind == "" && m.Source == nil)) {
		return app, errElsewhere
	}
	if reset && p.live != nil {
		if p.live.turns.inUseLocked(id) {
			return app, errBusy
		}
		access := p.live.appAccess(id)
		if !access.TryLock() {
			return app, errBusy
		}
		defer access.Unlock()
	}
	check := p.check
	if check == nil {
		check = func(a AppInfo) error { return validateOffline(data, a, nil) }
	}
	if err := check(app); err != nil {
		return app, err
	}
	if inPlace {
		if _, err := commitLocked(data, id, "Installed "+app.Name+" "+app.Version); err != nil {
			return app, err
		}
		if err := sealAsMade(data, app); err != nil {
			return app, err
		}
		if p.live != nil {
			return app, p.live.placeApp(app)
		}
		return app, nil
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".installing-")
	if err != nil {
		return app, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if nested, err := inside(src, tmp); err != nil || nested {
		return app, errors.New("cannot install a folder containing the profile")
	}
	if err := copyTree(src, tmp); err != nil {
		return app, err
	}
	stage, err := readApp(tmp)
	if err != nil || stage.manifestSum != app.manifestSum {
		return app, errors.New("the app changed while it was being installed")
	}
	files := []string{tmp}
	if reset {
		// Move the old app, folders, state and entire repository aside together.
		files = append(files, "", "", "")
		m = appMeta{Installation: randID()}
	} else if exists {
		if _, err := commitLocked(data, id, "As it was"); err != nil {
			return app, err
		}
	}
	m.Source, m.Kind = p.origin, p.kind
	var old *appState
	var nodes map[string]bool
	var retire func() error
	if reset && p.live != nil {
		nodes = p.live.appNodes(id)
		old = p.live.state(id)
		old.mu.Lock()
		defer old.mu.Unlock()
		retire = func() error { return p.live.retire(id, nodes) }
	}
	err = publishApp(data, app, p.live, files, func() error {
		if _, err := commitLocked(data, id, fmt.Sprintf("Installed %s %s", app.Name, app.Version)); err != nil {
			return err
		}
		if reset {
			// The identity moves with the repository. Losing apps.json must
			// never restore the original browser origin.
			if err := writeAtomic(installationFile(data, id), []byte(m.Installation)); err != nil {
				return err
			}
			if err := unseal(data, id); err != nil {
				return err
			}
		}
		if err := setMeta(data, id, func(target *appMeta) { *target = m }); err != nil {
			return err
		}
		return sealAsMade(data, app)
	}, retire)
	if err == nil && old != nil {
		p.live.clearInstallation(id, old)
	}
	return app, err
}

// Publish the files and live graph as part of the same journaled operation.
// A competing connection can take a name after validation. In that case
// the graph refuses the change and the old files must stay active as well.
func publishApp(data string, app AppInfo, live *shell, files []string, finish, retire func() error) error {
	published := false
	err := replaceAll(data, app.ID, files, func() error {
		if err := finish(); err != nil {
			return err
		}
		if live == nil {
			return nil
		}
		if err := live.updateGraph(app, true); err != nil {
			return err
		}
		published = true
		if retire != nil {
			return retire()
		}
		return nil
	})
	if !published {
		return err
	}
	if err != nil {
		if _, ok := live.installed(app.ID); ok {
			return errors.Join(err, live.reloadApp(app.ID))
		}
		return errors.Join(err, live.g.Replace("app:"+app.ID, nil, nil))
	}
	live.discoverApp(app)
	return nil
}

// Do not silently attach a new installation to an orphaned document,
// directory or history, even if its app.json is gone.
func unusedApp(data, id string, m appMeta) error {
	if m != (appMeta{}) {
		return errElsewhere
	}
	for _, p := range transactionPaths(data, id)[1:] {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return errElsewhere
		}
	}
	return nil
}

func makerUpdate(data string, app AppInfo, m appMeta) bool {
	previous := m.LockedVersion
	if previous == "" {
		have, err := readApp(appDir(data, app.ID))
		if err != nil {
			return false
		}
		previous = have.Version
	}
	return numericVersion(app.Version) && (!numericVersion(previous) || newer(app.Version, previous))
}
