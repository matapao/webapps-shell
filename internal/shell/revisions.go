package shell

// An app's revisions: its folder (apps/<id>) is the work tree of a git
// repository kept beside it (revisions/<id>), on this computer alone and never
// served. Each install, each turn of the app's maker that changed it and each
// going back is a commit, so every version is kept and what changed is a diff
// of its files. A copy of an app has its history and all, under an id of its
// own. The person can lock an app: then no agent changes it, and it is not
// copied or put back.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/diff"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// revMu keeps one change at a time to any app's folder and repository.
var revMu sync.Mutex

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
				fc.Patch = b.String()
				if len(fc.Patch) > maxPatch {
					fc.Patch = fc.Patch[:maxPatch] + "\n…"
				}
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
func restore(data, id, hash string) (string, error) {
	revMu.Lock()
	defer revMu.Unlock()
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
	tmp := dest + ".restoring"
	_ = os.RemoveAll(tmp)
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
	if err == nil {
		err = swapIn(tmp, dest)
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	return commitLocked(data, id, "Back to: "+firstLine(c.Message))
}

// copyApp copies an app, its history and all, to a new id with name, and says what it is.
func copyApp(data, id, name string) (AppInfo, error) {
	revMu.Lock()
	defer revMu.Unlock()
	src, err := readApp(appDir(data, id))
	if err != nil {
		return src, err
	}
	if _, err := commitLocked(data, id, "As it was"); err != nil {
		return src, err
	}
	if name == "" {
		name = src.Name + " (copy)"
	}
	newID := freeID(data, id+"-copy")
	if err := copyTree(revDir(data, id), revDir(data, newID)); err != nil {
		return src, err
	}
	if err := copyTree(appDir(data, id), appDir(data, newID)); err != nil {
		_ = os.RemoveAll(revDir(data, newID))
		return src, err
	}
	if err := rewriteManifest(appDir(data, newID), newID, name); err != nil {
		return src, err
	}
	if _, err := commitLocked(data, newID, "A copy of "+src.Name); err != nil {
		return src, err
	}
	return readApp(appDir(data, newID))
}

// newApp is a new app named name: its app.json and an empty page, the first revision.
func newApp(data, name string) (AppInfo, error) {
	revMu.Lock()
	defer revMu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 60 {
		return AppInfo{}, errors.New("an app's name is 1 to 60 characters")
	}
	id := freeID(data, slug(name))
	dir := appDir(data, id)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // an app's folders hold its page, served as web files
		return AppInfo{}, err
	}
	manifest, _ := json.MarshalIndent(map[string]any{"id": id, "name": name, "version": "0.1.0"}, "", "  ")
	page := "<!doctype html>\n<html>\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" +
		htmlEscape(name) + "</title>\n</head>\n<body>\n</body>\n</html>\n"
	if err := os.WriteFile(filepath.Join(dir, "app.json"), append(manifest, '\n'), 0o644); err != nil { //nolint:gosec // an app's files are its page, served as web files
		return AppInfo{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0o644); err != nil { //nolint:gosec // an app's files are its page, served as web files
		return AppInfo{}, err
	}
	if _, err := commitLocked(data, id, "Made "+name); err != nil {
		return AppInfo{}, err
	}
	return readApp(dir)
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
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

// freeID is base, or base-2, base-3 … : the first no app has, nor its revisions.
func freeID(data, base string) string {
	if len(base) > 56 {
		base = strings.Trim(base[:56], "-")
	}
	for i := 1; ; i++ {
		id := base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		_, errA := os.Stat(appDir(data, id))
		_, errR := os.Stat(revDir(data, id))
		if errors.Is(errA, fs.ErrNotExist) && errors.Is(errR, fs.ErrNotExist) && id != "shell" {
			return id
		}
	}
}

// rewriteManifest sets an app.json's id and name, and keeps the rest as it was.
func rewriteManifest(dir, id, name string) error {
	file := filepath.Join(dir, "app.json")
	b, err := os.ReadFile(file) //nolint:gosec // the app.json of an app in the shell's own data folder
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("app.json: %w", err)
	}
	m["id"], m["name"] = id, name
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(out, '\n'), 0o644) //nolint:gosec // an app's files are its page, served as web files
}

// copyTree copies a folder's regular files and folders to dst, which it makes.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755) //nolint:gosec // an app's folders hold its page, served as web files
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(p) //nolint:gosec // a file of the app folder the person installs, or the shell's own
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		return writeFile(to, in)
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

// swapIn puts the folder tmp in dest's place.
func swapIn(tmp, dest string) error {
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// ------------------------------------------------------------- locks ---

// appMeta is what the shell keeps of an app beside its folder: the person's
// lock, the app it is a copy of, and the folder it is also kept in (storage.go).
type appMeta struct {
	Locked  bool   `json:"locked,omitempty"`
	Maker   bool   `json:"maker,omitempty"` // locked by its maker (seal.go)
	CopyOf  string `json:"copyOf,omitempty"`
	Storage string `json:"storage,omitempty"`
	// Source: where it was installed from (catalogue.go), to offer what comes after it there.
	Source *source `json:"source,omitempty"`
	// Shares: the other apps the person lets use what it offers (offers.go).
	Shares []string `json:"shares,omitempty"`
}

var metaMu sync.Mutex

func metaFile(data string) string { return filepath.Join(data, "apps.json") }

func readMeta(data string) map[string]appMeta {
	out := map[string]appMeta{}
	b, err := os.ReadFile(metaFile(data))
	if err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func metaOf(data, id string) appMeta {
	metaMu.Lock()
	defer metaMu.Unlock()
	return readMeta(data)[id]
}

// setMeta changes what the shell keeps of an app.
func setMeta(data, id string, change func(*appMeta)) error {
	metaMu.Lock()
	defer metaMu.Unlock()
	all := readMeta(data)
	m := all[id]
	change(&m)
	if b, _ := json.Marshal(m); string(b) == "{}" {
		delete(all, id)
	} else {
		all[id] = m
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	tmp := metaFile(data) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, metaFile(data))
}
