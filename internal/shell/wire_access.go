package shell

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/matapao/indre/mount"
)

// wireAccess owns the person's local grants. This file is outside every
// app directory. Neither pages, turns nor a chat have a route to change it.
type wireAccess struct {
	mount.Table
	mu       sync.Mutex
	file     string
	approved []mount.Approval
}

// A grant follows the installed app's browser identity across port and
// token changes. Verify the same metadata used to derive that identity.
func (s *shell) wireHost(id string) string {
	app, ok := s.installed(id)
	if !ok {
		return ""
	}
	m := metaOf(s.data, id)
	if !s.validApp(app, m) {
		return ""
	}
	return s.browserHost(id, m)
}

func validInstallation(host string) bool {
	id, generation, has := strings.Cut(host, ".")
	return appID.MatchString(id) && (!has || len(generation) == 32 && strings.Trim(generation, "0123456789abcdef") == "")
}

func validApprovals(list []mount.Approval) bool {
	seen := make(map[mount.Approval]bool, len(list))
	for _, a := range list {
		if !a.Valid() || !validInstallation(a.From) || !validInstallation(a.To) || seen[a] {
			return false
		}
		seen[a] = true
	}
	return true
}

// Close the file before load replaces stale grants. Windows refuses to
// rename over a file that is still open for reading.
func readWireApprovals(file string) ([]mount.Approval, error) {
	root, err := confinedRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := treeFile(root, filepath.Base(file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, mount.ErrDenied
	}
	b, err := readLimit(f, 1<<20)
	if err != nil {
		return nil, err
	}
	var list []mount.Approval
	if json.Unmarshal(b, &list, json.RejectUnknownMembers(true)) != nil || !validApprovals(list) {
		return nil, mount.ErrDenied
	}
	return list, nil
}

// Load once, before admission starts. Missing or invalid state gives no
// import rights. The full installation identities survive a restart.
func (a *wireAccess) load(s *shell) error {
	a.file = filepath.Join(s.data, "wire-approvals.json")
	list, err := readWireApprovals(a.file)
	if err != nil {
		return err
	}
	// A stale bare id must not become a grant on a future first install.
	active := map[string]string{}
	current := func(host string) bool {
		id, _, _ := strings.Cut(host, ".")
		if _, seen := active[id]; !seen {
			active[id] = s.wireHost(id)
		}
		return active[id] == host
	}
	live := slices.DeleteFunc(list, func(g mount.Approval) bool { return !current(g.From) || !current(g.To) })
	if len(live) != len(list) {
		return a.replaceLocked(live)
	}
	if err := a.ReplaceApprovals(live); err != nil {
		return err
	}
	a.approved = live
	return nil
}

// replaceLocked publishes only after atomic replacement of the local file.
// Changes are local to the host. There is no approval UI or API yet.
func (a *wireAccess) replaceLocked(list []mount.Approval) error {
	if !validApprovals(list) {
		return mount.ErrDenied
	}
	b, err := json.Marshal(list)
	if err != nil || len(b) > 1<<20 {
		return mount.ErrDenied
	}
	if err := writeAtomic(a.file, b); err != nil {
		return err
	}
	if err := a.ReplaceApprovals(list); err != nil {
		return err
	}
	a.approved = slices.Clone(list)
	return nil
}

// Retire both sides of a grant before releasing the installation lock.
func (a *wireAccess) retire(host string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(a.approved), func(g mount.Approval) bool { return g.From == host || g.To == host })
	if len(next) != len(a.approved) {
		return a.replaceLocked(next)
	}
	return nil
}
