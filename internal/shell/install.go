package shell

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

type installation struct {
	live         *shell // with the turns lock held
	kind         string
	origin       *source
	id           string
	newOnly      bool // Assistant folder imports cannot replace an installed app
	fromChat     bool // preserve the installation and its approved network access
	check        func(AppInfo) error
	retireLegacy func() error
}

// At startup no app graph is live yet. Retire the old installation's
// persisted permissions without opening any connector or starting devices.
func retireLegacy(data string, old AppInfo, srv *gates.Server) error {
	r, _, err := readRegistry(filepath.Join(data, "registry.json"))
	if err != nil {
		return err
	}
	r.g = srv.Graph()
	s := &shell{data: data, srv: srv, registry: r}
	if s.remote, err = openRemote(s); err != nil {
		return err
	}
	nodes := make(map[string]bool)
	if old.Graph != nil {
		for name := range old.Graph.Nodes {
			nodes[graph.Canon(old.nodeName(name))] = true
		}
	}
	for _, c := range r.conns {
		if c.App != old.ID {
			continue
		}
		if c.Kind == "mcp" {
			nodes[c.prefix()] = true
			continue
		}
		for name := range c.Nodes {
			nodes[graph.Canon(c.prefix()+"_"+name)] = true
		}
	}
	return s.retire(old.ID, nodes)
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

func installFolder(data, src string, check func(AppInfo) error) (AppInfo, error) {
	lock, err := lockProfile(data)
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = lock.Close() }()
	return (installation{kind: "folder", check: check}).install(data, src)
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
		if other.ID != app.ID && other.Graph != nil && s.validApp(other, metaOf(data, other.ID)) {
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
	mode, err := p.target(data, src, app, m)
	if err != nil {
		return app, err
	}
	if p.newOnly && mode != installNew {
		return app, errors.New("the app is already installed, use read_app and deploy_app to edit it")
	}
	if p.fromChat {
		if mode == installReset {
			return app, errElsewhere
		}
		// A new app has no grants. Updates must preserve even the grants
		// an incoming folder omitted.
		if !approvedReach(app, m) {
			return app, errNewReach
		}
	}
	if mode == installReset && p.live != nil {
		access := p.live.appAccess(id)
		if p.live.turns.inUseLocked(id) || !access.TryLock() {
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
	if mode == installHere {
		rev, err := commitLocked(data, id, "Installed "+app.Name+" "+app.Version)
		if err != nil {
			return app, err
		}
		if err := sealAsMade(data, app); err != nil {
			return app, err
		}
		if err := approveReach(data, app); err != nil {
			return app, err
		}
		if p.live != nil {
			err = p.live.placeApp(app)
			p.live.published(id, rev, err)
		}
		return app, err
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
	if p.newOnly || mode != installNew {
		if err := entryPage(tmp); err != nil {
			return app, err
		}
	}
	return app, p.publish(data, tmp, app, m, mode)
}

// One decision governs both the files to replace and permissions to retire.
type installMode uint8

const (
	installNew    installMode = iota
	installHere               // already in the live folder
	installUpdate             // same source, preserve history and data
	installReset              // unrelated source, replace the entire installation
)

func (p installation) target(data, src string, app AppInfo, m appMeta) (installMode, error) {
	shippedUpdate := p.kind == "shipped" && m.Kind == "shipped" && m.Maker && m.Source == nil
	if err := m.replaceable(p.origin); err != nil && !shippedUpdate {
		return 0, err
	}
	if m.Maker && !makerUpdate(data, app, m) {
		return 0, errMakerLocked
	}
	dest := appDir(data, app.ID)
	exists, err := existsForSwap(dest)
	if err != nil {
		return 0, err
	}
	if !exists {
		return installNew, unusedApp(data, app.ID, m)
	}
	if have, err := readApp(dest); err != nil || have.ID != app.ID {
		return 0, errElsewhere
	}
	switch {
	case same(src, dest):
		return installHere, nil
	case p.continuous(m):
		return installUpdate, nil
	case p.retireLegacy != nil && m == (appMeta{}):
		// A bundled app predating source records starts over on startup.
		return installReset, nil
	case p.live == nil || p.kind == "folder" && m.Kind == "" && m.Source == nil:
		return 0, errElsewhere
	}
	return installReset, nil
}

func (p installation) publish(data, tmp string, app AppInfo, m appMeta, mode installMode) error {
	id := app.ID
	files := []string{tmp}
	var retire func() error
	var old *appState
	var oldHost string
	switch mode {
	case installReset:
		retire = p.retireLegacy
		if p.live != nil {
			nodes := p.live.appNodes(id)
			oldHost = p.live.browserHost(id, m)
			old = p.live.state(id)
			old.mu.Lock()
			defer old.mu.Unlock()
			retire = func() error {
				if err := p.live.retire(id, nodes); err != nil {
					return err
				}
				return p.live.wires.retire(oldHost)
			}
		}
		// Move the old app, folders, state and entire repository aside together.
		files = append(files, "", "", "")
		m = appMeta{Installation: randID()}
	case installUpdate:
		if _, err := commitLocked(data, id, "As it was"); err != nil {
			return err
		}
	}
	m.Source, m.Kind = p.origin, p.kind
	var rev string
	err := publishApp(data, app, p.live, files, func() error {
		var err error
		rev, err = commitLocked(data, id, "Installed "+app.Name+" "+app.Version)
		if err != nil {
			return err
		}
		if mode == installReset {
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
	p.live.published(id, rev, err)
	if err == nil && old != nil {
		p.live.wires.Forget(oldHost)
		p.live.clearInstallation(id, old)
	}
	return err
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
		if err := approveReach(data, app); err != nil {
			return err
		}
		if live != nil {
			if err := live.updateGraph(app, true); err != nil {
				return err
			}
			published = true
		}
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
