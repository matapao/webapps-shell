package shell

// An app's revisions: its folder (apps/<id>) is the work tree of a git
// repository kept beside it (revisions/<id>), on this computer alone and never
// served. Each install, each turn of the app's maker that changed it and each
// going back is a commit, so every version is kept and what changed is a diff
// of its files. A copy of an app has its history and all, under an id of its
// own. The person can lock an app: then no agent changes it, and it is not
// copied or put back.

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/diff"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"

	"github.com/matapao/webapps-shell/internal/textutil"
)

// revMu keeps one change at a time to any app's folder and repository.
var revMu sync.RWMutex

// revision is one commit of an app, as the person reads it.
type revision struct {
	Hash    string    `json:"hash"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	Files   int       `json:"files"`
	Added   int       `json:"added"`
	Removed int       `json:"removed"`
}

// fileChange is one file a revision changed, with its unified diff.
type fileChange struct {
	Path    string `json:"path"`
	From    string `json:"from,omitempty"` // renamed or moved from
	Status  string `json:"status"`         // added | removed | changed
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Binary  bool   `json:"binary,omitempty"`
	Patch   string `json:"patch,omitempty"`
}

// maxPatch is the most of one file's diff shown.
const maxPatch = 256 << 10

var errLocked = errors.New("the app is locked: unlock it in WebApps first")

func appDir(data, id string) string { return filepath.Join(data, "apps", id) }
func revDir(data, id string) string { return filepath.Join(data, "revisions", id) }

// repoOf is the app's repository, made the first time.
func repoOf(data, id string) (*git.Repository, error) {
	if !appID.MatchString(id) {
		return nil, errors.New("no such app")
	}
	dir := revDir(data, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault())
	repo, err := git.Open(st, osfs.New(appDir(data, id)))
	if errors.Is(err, git.ErrRepositoryNotExists) {
		repo, err = git.Init(st, osfs.New(appDir(data, id)))
	}
	return repo, err
}

// commitLocked keeps the app's folder as it is now as a revision; "" when
// nothing changed. revMu is held.
func commitLocked(data, id, message string) (string, error) {
	repo, err := repoOf(data, id)
	if err != nil {
		return "", err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		return "", err
	}
	// A page may need generated assets ignored by its own development
	// repository. Include every served file in WebApps' private history.
	paths, err := filesOf(appDir(data, id))
	if err != nil {
		return "", err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return "", err
	}
	tracked := make(map[string]bool, len(idx.Entries))
	for _, entry := range idx.Entries {
		tracked[entry.Name] = true
	}
	for _, name := range paths {
		if !tracked[name] {
			if err := wt.AddWithOptions(&git.AddOptions{Path: name, SkipStatus: true}); err != nil {
				return "", err
			}
		}
	}
	sig := &object.Signature{Name: "WebApps", Email: "webapps@localhost", When: time.Now()}
	h, err := wt.Commit(message, &git.CommitOptions{Author: sig})
	if errors.Is(err, git.ErrEmptyCommit) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return h.String(), nil
}

// commitApp keeps the app's folder as it is now as a revision.
func commitApp(data, id, message string) (string, error) {
	revMu.Lock()
	defer revMu.Unlock()
	return commitLocked(data, id, message)
}

// head is the app's newest revision, "" before its first.
func head(data, id string) string {
	revMu.Lock()
	defer revMu.Unlock()
	repo, err := repoOf(data, id)
	if err != nil {
		return ""
	}
	ref, err := repo.Head()
	if err != nil {
		return ""
	}
	return ref.Hash().String()
}

// revisions are the app's commits, the newest first, at most n.
func revisions(data, id string, n int) ([]revision, error) {
	revMu.Lock()
	defer revMu.Unlock()
	// An app installed before it had revisions: as it is now, the first.
	if _, err := commitLocked(data, id, "As it was"); err != nil {
		return nil, err
	}
	repo, err := repoOf(data, id)
	if err != nil {
		return nil, err
	}
	iter, err := repo.Log(&git.LogOptions{})
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return []revision{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	out := []revision{}
	for len(out) < n {
		c, err := iter.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		r := revision{Hash: c.Hash.String(), Message: strings.TrimSpace(c.Message), At: c.Author.When}
		if stats, err := c.Stats(); err == nil {
			r.Files = len(stats)
			for _, s := range stats {
				r.Added += s.Addition
				r.Removed += s.Deletion
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// commitOf is the app's commit named by hash.
func commitOf(repo *git.Repository, hash string) (*object.Commit, error) {
	if !plumbing.IsHash(hash) {
		return nil, errors.New("no such revision")
	}
	c, err := repo.CommitObject(plumbing.NewHash(hash))
	if err != nil {
		return nil, errors.New("no such revision")
	}
	return c, nil
}

// changes are the files a revision changed from the one before it.
func changes(data, id, hash string) ([]fileChange, error) {
	revMu.Lock()
	defer revMu.Unlock()
	repo, err := repoOf(data, id)
	if err != nil {
		return nil, err
	}
	c, err := commitOf(repo, hash)
	if err != nil {
		return nil, err
	}
	to, err := c.Tree()
	if err != nil {
		return nil, err
	}
	from := &object.Tree{}
	if c.NumParents() > 0 {
		p, err := c.Parent(0)
		if err != nil {
			return nil, err
		}
		if from, err = p.Tree(); err != nil {
			return nil, err
		}
	}
	diffs, err := object.DiffTree(from, to)
	if err != nil {
		return nil, err
	}
	patch, err := diffs.Patch()
	if err != nil {
		return nil, err
	}
	out := []fileChange{}
	for _, fp := range patch.FilePatches() {
		f, t := fp.Files()
		fc := fileChange{Binary: fp.IsBinary(), Status: "changed"}
		switch {
		case f == nil && t != nil:
			fc.Path, fc.Status = t.Path(), "added"
		case t == nil && f != nil:
			fc.Path, fc.Status = f.Path(), "removed"
		case f != nil && t != nil:
			fc.Path = t.Path()
			if f.Path() != t.Path() {
				fc.From = f.Path()
			}
		}
		for _, ch := range fp.Chunks() {
			n := strings.Count(ch.Content(), "\n")
			if !strings.HasSuffix(ch.Content(), "\n") && ch.Content() != "" {
				n++
			}
			switch ch.Type() {
			case diff.Add:
				fc.Added += n
			case diff.Delete:
				fc.Removed += n
			}
		}
		if !fc.Binary {
			var b strings.Builder
			if err := diff.NewUnifiedEncoder(&b, diff.DefaultContextLines).Encode(onePatch{fp}); err == nil {
				fc.Patch = textutil.Clip(b.String(), maxPatch)
			}
		}
		out = append(out, fc)
	}
	return out, nil
}

// onePatch is one file's patch, as the unified encoder takes a patch.
type onePatch struct{ fp diff.FilePatch }

func (p onePatch) FilePatches() []diff.FilePatch { return []diff.FilePatch{p.fp} }
func (p onePatch) Message() string               { return "" }

// restore puts the app's files back as a revision had them, as a revision of
// its own: nothing after it is lost.
func restoreRevision(data, id, hash string, live *shell, check func(AppInfo) error) (string, error) {
	revMu.Lock()
	defer revMu.Unlock()
	if metaOf(data, id).Locked {
		return "", errLocked
	}
	repo, err := repoOf(data, id)
	if err != nil {
		return "", err
	}
	c, err := commitOf(repo, hash)
	if err != nil {
		return "", err
	}
	if _, err := commitLocked(data, id, "Before going back"); err != nil {
		return "", err
	}
	dest := appDir(data, id)
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".restoring-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	files, err := c.Files()
	if err != nil {
		return "", err
	}
	err = files.ForEach(func(f *object.File) error {
		to := filepath.Join(tmp, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(to, tmp+string(filepath.Separator)) {
			return fmt.Errorf("a file outside the app: %s", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil { //nolint:gosec // an app's folders hold its page, served as web files
			return err
		}
		r, err := f.Reader()
		if err != nil {
			return err
		}
		defer func() { _ = r.Close() }()
		return writeFile(to, r)
	})
	if err != nil {
		return "", err
	}
	app, err := readApp(tmp)
	if err != nil {
		return "", err
	}
	if app.ID != id {
		current, err := readApp(dest)
		if err != nil || current.ID != id || metaOf(data, id).CopyOf == "" {
			return "", errors.New("the revision belongs to another app")
		}
		if err := rewriteManifest(tmp, id, current.Name); err != nil {
			return "", err
		}
		app, err = readApp(tmp)
		if err != nil {
			return "", err
		}
	}
	if app.Editable != nil && !*app.Editable {
		return "", errMakerLocked
	}
	if err := entryPage(tmp); err != nil {
		return "", err
	}
	if err := check(app); err != nil {
		return "", err
	}
	if !approvedReach(app, metaOf(data, id)) {
		return "", errNewReach
	}
	var rev string
	err = publishApp(data, app, live, []string{tmp}, func() error {
		var e error
		rev, e = commitLocked(data, id, "Back to: "+textutil.FirstLine(c.Message))
		return e
	}, nil)
	live.published(id, rev, err)
	return rev, err
}

// copyApp copies an app, its history and all, to a new id with name, and says what it is.
func (s *shell) copyApp(id, name string, device *Device) (AppInfo, error) {
	data := s.data
	revMu.Lock()
	defer revMu.Unlock()
	if metaOf(data, id).Locked {
		return AppInfo{}, errLocked
	}
	src, err := readApp(appDir(data, id))
	if err != nil {
		return src, err
	}
	if src.ID != id || !approvedReach(src, metaOf(data, id)) {
		return src, errNewReach
	}
	if _, err := commitLocked(data, id, "As it was"); err != nil {
		return src, err
	}
	if name == "" {
		name = src.Name + " (copy)"
	}
	newID, err := freeID(data, id+"-copy")
	if err != nil {
		return src, err
	}
	work, err := os.MkdirTemp(data, ".copy-")
	if err != nil {
		return src, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := copyTree(revDir(data, id), revDir(work, newID)); err != nil {
		return src, err
	}
	// The revision objects are shared history. The identity is never copied.
	if err := os.Remove(installationFile(work, newID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return src, err
	}
	dir := appDir(work, newID)
	if err := copyTree(appDir(data, id), dir); err != nil {
		return src, err
	}
	if staged, err := readApp(dir); err != nil || staged.manifestSum != src.manifestSum {
		return src, errChanged
	}
	if err := rewriteManifest(dir, newID, name); err != nil {
		return src, err
	}
	app, err := readApp(dir)
	if err != nil {
		return src, err
	}
	if err := s.validateAppGraph(app); err != nil {
		return src, err
	}
	if _, err := commitLocked(work, newID, "A copy of "+src.Name); err != nil {
		return src, err
	}
	err = s.publishCopy(id, app, []string{dir, "", "", revDir(work, newID)}, device)
	return app, err
}

func recordLocalApp(data, id, copyOf string) error {
	if next := metaOf(data, id).Installation; next != "" {
		if err := writeAtomic(installationFile(data, id), []byte(next)); err != nil {
			return err
		}
	}
	return setMeta(data, id, func(m *appMeta) { m.Kind, m.CopyOf, m.Reach = "folder", copyOf, offlineReach })
}

// newApp is a new app named name: its app.json and an empty page, the first revision.
func newApp(data, name string) (AppInfo, error) {
	revMu.Lock()
	defer revMu.Unlock()
	id, err := freeID(data, slug(name))
	if err != nil {
		return AppInfo{}, err
	}
	work, err := os.MkdirTemp(data, ".new-")
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	app, err := prepareApp(work, id, name)
	if err != nil {
		return app, err
	}
	err = replaceAll(data, id, []string{appDir(work, id)}, func() error {
		if _, err := commitLocked(data, id, "Made "+app.Name); err != nil {
			return err
		}
		return recordLocalApp(data, id, "")
	})
	return app, err
}

const (
	starterVersion  = "0.1.0"
	maxAppNameRunes = 60
)

func starterFiles(id, name string) (manifest, page []byte) {
	b, _ := json.MarshalIndent(map[string]any{"id": id, "name": name, "version": starterVersion}, "", "  ")
	body := "<!doctype html>\n<html>\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" +
		html.EscapeString(name) + "</title>\n</head>\n<body>\n</body>\n</html>\n"
	return append(b, '\n'), []byte(body)
}

// Check the page only when the manifest already matches the generated one.
func isStarter(data string, app AppInfo, m appMeta) bool {
	if m.Kind != "folder" || m.Locked || m.CopyOf != "" || m.Source != nil || app.Version != starterVersion ||
		utf8.RuneCountInString(app.Name) > maxAppNameRunes || strings.TrimSpace(app.Name) != app.Name {
		return false
	}
	manifest, page := starterFiles(app.ID, app.Name)
	if sha256.Sum256(manifest) != app.manifestSum {
		return false
	}
	got, err := readConfined(appDir(data, app.ID), "index.html", int64(len(page)))
	return err == nil && bytes.Equal(got, page)
}

func prepareApp(data, id, name string) (AppInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxAppNameRunes {
		return AppInfo{}, errors.New("an app's name is 1 to 60 characters")
	}
	dir := appDir(data, id)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // an app's folders hold its page, served as web files
		return AppInfo{}, err
	}
	manifest, page := starterFiles(id, name)
	if err := os.WriteFile(filepath.Join(dir, "app.json"), manifest, 0o644); err != nil { //nolint:gosec // an app's files are its page, served as web files
		return AppInfo{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), page, 0o644); err != nil { //nolint:gosec // an app's files are its page, served as web files
		return AppInfo{}, err
	}
	return readApp(dir)
}

// slug is an id made of a name: lowercase letters, digits and dashes.
func slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case r == 'æ':
			b.WriteString("ae")
			dash = false
		case r == 'ø' || r == 'ö':
			b.WriteRune('o')
			dash = false
		case r == 'å' || r == 'ä' || r == 'á' || r == 'à':
			b.WriteRune('a')
			dash = false
		case r == 'é' || r == 'è':
			b.WriteRune('e')
			dash = false
		case r == 'ü':
			b.WriteRune('u')
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteRune('-')
				dash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" || s == "shell" {
		s = "app"
	}
	return s
}

// Generated apps must never inherit an orphan's data, settings or history.
// A tombstone contains only the next origin, set after a completed reset.
func freeID(data, base string) (string, error) {
	all, err := readMetaChecked(data)
	if err != nil {
		return "", err
	}
	if len(base) > 56 {
		base = strings.Trim(base[:56], "-")
	}
next:
	for i := 1; ; i++ {
		id := base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		m := all[id]
		if id == "shell" || !m.vacant() {
			continue
		}
		for _, file := range append(transactionPaths(data, id), sealFile(data, id), journal(data, id)) {
			if _, err := os.Lstat(file); err == nil {
				continue next
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
		}
		return id, nil
	}
}

// rewriteManifest sets an app.json's id and name, and keeps the rest as it was.
func rewriteManifest(dir, id, name string) error {
	file := filepath.Join(dir, "app.json")
	b, err := os.ReadFile(file) //nolint:gosec // the app.json of an app in the shell's own data folder
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("app.json: %w", err)
	}
	var oldID string
	if m == nil || json.Unmarshal(m["id"], &oldID) != nil {
		return errors.New("invalid app.json id")
	}
	// readApp accepts case variants here. Replace existing spellings
	// without decoding unrelated fields such as numbers in tool schemas.
	hasGraph, toolsKey := false, "localTools"
	for key := range m {
		switch {
		case strings.EqualFold(key, "name"):
			delete(m, key)
		case strings.EqualFold(key, "graph"):
			hasGraph = true
		case strings.EqualFold(key, "localTools"):
			toolsKey = key
		}
	}
	if oldID != id && hasGraph {
		delete(m, toolsKey)
		m["localTools"] = json.RawMessage("true")
	}
	m["id"], _ = json.Marshal(id)
	m["name"], _ = json.Marshal(name)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(out, '\n'), 0o644) //nolint:gosec // an app's files are its page, served as web files
}

// copyTree copies a folder's regular files and folders to dst, which it makes.
func copyTree(src, dst string) error {
	root, err := confinedRoot(src)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	out, err := confinedRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	return fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return out.MkdirAll(filepath.FromSlash(rel), 0700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("not a regular file: %s", rel)
		}
		in, err := treeFile(root, rel)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		f, err := out.OpenFile(filepath.FromSlash(rel), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, in)
		return errors.Join(err, f.Close())
	})
}

func writeFile(to string, r io.Reader) error {
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // an app's files are its page, served as web files
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// ------------------------------------------------------------- locks ---

// appMeta is what the shell keeps of an app beside its folder: the person's
// lock, the app it is a copy of, and the folder it is also kept in (storage.go).
type appMeta struct {
	Installation  string `json:"installation,omitempty"` // changes only across unrelated installs
	Reach         string `json:"reach,omitempty"`        // approved network configuration, private to the profile
	Kind          string `json:"kind,omitempty"`         // folder, file, catalogue or shipped
	LockedVersion string `json:"lockedVersion,omitempty"`
	Locked        bool   `json:"locked,omitempty"`
	Maker         bool   `json:"maker,omitempty"` // locked by its maker (seal.go)
	CopyOf        string `json:"copyOf,omitempty"`
	Storage       string `json:"storage,omitempty"`
	// Source: where it was installed from (catalogue.go), to offer what comes after it there.
	Source *source `json:"source,omitempty"`
}

var metaMu sync.Mutex

// Deletion reserves a fresh identity for the next installation of the same id.
func (m appMeta) vacant() bool { return m == (appMeta{Installation: m.Installation}) }

func metaFile(data string) string { return filepath.Join(data, "apps.json") }

func readMetaChecked(data string) (map[string]appMeta, error) {
	out := map[string]appMeta{}
	b, err := readProfileFile(metaFile(data))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return nil, errors.New("could not verify app settings")
	}
	return out, nil
}
func readMeta(data string) map[string]appMeta {
	m, _ := readMetaChecked(data)
	return m
}

func installationFile(data, id string) string {
	return filepath.Join(revDir(data, id), "webapps-installation")
}

func metaOf(data, id string) appMeta {
	metaMu.Lock()
	defer metaMu.Unlock()
	return checkedMeta(data, id, readMeta(data))
}

// Lists hold revMu for one snapshot. Read the profile once and still
// verify the installation marker and lock of every app separately.
func (s *shell) metaSnapshot() map[string]appMeta {
	metaMu.Lock()
	defer metaMu.Unlock()
	return readMeta(s.data)
}

func checkedMeta(data, id string, all map[string]appMeta) appMeta {
	m, ok := all[id]
	if all == nil || m.Maker && !m.Locked {
		return appMeta{Locked: true, Maker: true, Installation: "unavailable"}
	}
	if !appID.MatchString(id) {
		// No app's id, so no app's files to look at (on a disk that ignores
		// case, "App" would be another's), and nothing of an app's changed by it.
		return appMeta{Locked: true, Maker: true, Installation: m.Installation}
	}
	marker, e := readStored(installationFile(data, id), int64(len(m.Installation)))
	needsMarker := m.Installation != "" && m.Kind != ""
	if missing := errors.Is(e, fs.ErrNotExist); (missing && needsMarker) || (!missing && (e != nil || m.Installation == "" || string(marker) != m.Installation)) {
		return appMeta{Locked: true, Maker: true, Installation: "unavailable"}
	}
	if !ok {
		if _, e := os.Stat(sealFile(data, id)); !errors.Is(e, fs.ErrNotExist) {
			return appMeta{Locked: true, Maker: true, Installation: m.Installation}
		}
	}
	if !m.Locked && !m.Maker {
		// Losing both records cannot turn a maker-locked manifest into a
		// locally editable app. It needs a verified source again.
		if app, err := readApp(appDir(data, id)); err == nil && app.Editable != nil && !*app.Editable {
			return appMeta{Locked: true, Maker: true, Installation: m.Installation}
		}
	}
	return m
}

// setMeta changes what the shell keeps of an app.
func setMeta(data, id string, change func(*appMeta)) error {
	metaMu.Lock()
	defer metaMu.Unlock()
	all, err := readMetaChecked(data)
	if err != nil {
		return err
	}
	m := all[id]
	change(&m)
	if m == (appMeta{}) {
		delete(all, id)
	} else {
		all[id] = m
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(metaFile(data), b)
}
