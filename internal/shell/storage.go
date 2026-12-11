package shell

// An app's storage. An app is always on this computer; the person may also
// keep it in a place of their own choosing: for now a folder, which may be a
// disk, or a folder their own cloud keeps in step (Google Drive, iCloud Drive,
// OneDrive, Dropbox, Jottacloud). After it changes, the app is kept there as it
// is: its files, its document and its folders' files.
//
// What goes there is plain files. Each file is stored once, named by its
// content's SHA-256 (files/ab/abcd…); each time the app is kept is a small JSON
// list of those names (kept/<time>-<computer>.json). Nothing there is ever
// changed, only added and, when old enough, removed, so a folder kept in step
// between computers never holds half of anything, and a slow disk is enough.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	keepAfter   = 20 * time.Second   // a change is kept this long after the last one
	keepNewest  = 100                // this many times kept, per computer, stay
	removeAfter = 7 * 24 * time.Hour // a file nothing lists any more goes when this old
)

var (
	sumName  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keptName = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-z0-9-]{1,40}\.json$`)

	errNotHere = errors.New("not all of it is in the folder yet: if it's in a cloud, let it finish syncing and try again")
)

// place is where an app can be kept: a folder now; a bucket or an account later.
type place interface {
	has(name string) bool
	put(dir string, r io.Reader) (string, error) // stores under its content's hash, below dir
	write(name string, b []byte) error           // whole or not at all
	read(name string) ([]byte, error)
	open(name string) (io.ReadCloser, error)
	list(dir string) ([]fs.DirEntry, error)
	remove(name string) error
	close() error
}

// folderPlace is a folder on this computer, which nothing outside it is reached through.
type folderPlace struct{ root *os.Root }

func openFolder(dir string) (*folderPlace, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("a folder is a whole path, from the top")
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("there's no folder at %s", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &folderPlace{root: root}, nil
}

func (f *folderPlace) has(name string) bool {
	_, err := f.root.Stat(name)
	return err == nil
}

func (f *folderPlace) put(dir string, r io.Reader) (string, error) {
	if err := f.root.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp := path.Join(dir, ".adding-"+randID())
	out, err := f.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), r)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	sum := hex.EncodeToString(h.Sum(nil))
	name := path.Join(dir, sum[:2], sum)
	if err == nil && f.has(name) {
		return sum, f.root.Remove(tmp)
	}
	if err == nil {
		err = f.root.MkdirAll(path.Dir(name), 0o700)
	}
	if err == nil {
		err = f.root.Rename(tmp, name)
	}
	if err != nil {
		_ = f.root.Remove(tmp)
		return "", err
	}
	return sum, nil
}

func (f *folderPlace) read(name string) ([]byte, error) { return f.root.ReadFile(name) }

func (f *folderPlace) open(name string) (io.ReadCloser, error) { return f.root.Open(name) }

func (f *folderPlace) list(dir string) ([]fs.DirEntry, error) {
	list, err := fs.ReadDir(f.root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return list, err
}

func (f *folderPlace) remove(name string) error { return f.root.Remove(name) }
func (f *folderPlace) close() error             { return f.root.Close() }

func (f *folderPlace) write(name string, b []byte) error {
	if err := f.root.MkdirAll(path.Dir(name), 0o700); err != nil {
		return err
	}
	tmp := name + ".adding"
	if err := f.root.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return f.root.Rename(tmp, name)
}

// keptApp is one time an app was kept: what each of its files was.
type keptApp struct {
	App      string            `json:"app"`
	Name     string            `json:"name"`
	Version  string            `json:"version,omitempty"`
	Revision string            `json:"revision,omitempty"`
	At       time.Time         `json:"at"`
	Computer string            `json:"computer"`
	Files    map[string]string `json:"files"`              // the app's own files, path → SHA-256
	Document string            `json:"document,omitempty"` // its document
	Folders  map[string]string `json:"folders,omitempty"`  // its folders' files, folder/path → SHA-256
}

func (k keptApp) same(o keptApp) bool {
	return k.Document == o.Document && maps.Equal(k.Files, o.Files) && maps.Equal(k.Folders, o.Folders)
}

// keptView is a time an app was kept, as the person sees it.
type keptView struct {
	Name     string    `json:"name"`
	At       time.Time `json:"at"`
	Computer string    `json:"computer"`
	Files    int       `json:"files"`
	Here     bool      `json:"here"` // kept by this computer
}

// keepStatus is how keeping an app went last.
type keepStatus struct {
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

type storage struct {
	s        *shell
	computer string
	delay    time.Duration

	mu   sync.Mutex // one keeping at a time
	sums map[string]fileSum

	tmu    sync.Mutex
	timers map[string]*time.Timer
	last   map[string]keepStatus
}

type fileSum struct {
	size int64
	mod  time.Time
	sum  string
}

func newStorage(s *shell) *storage {
	return &storage{s: s, computer: computerName(), delay: keepAfter,
		sums: map[string]fileSum{}, timers: map[string]*time.Timer{}, last: map[string]keepStatus{}}
}

// computerName is this computer's name, as a file's name may carry it.
func computerName() string {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(strings.ToLower(host), ".")
	b := []byte{}
	for _, c := range []byte(host) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b = append(b, c)
		} else if len(b) > 0 && b[len(b)-1] != '-' {
			b = append(b, '-')
		}
	}
	name := strings.Trim(string(b[:min(len(b), 40)]), "-")
	if name == "" {
		return "computer"
	}
	return name
}

// changed says an app changed: it is kept a while after its last change.
func (st *storage) changed(id string) {
	if id == "" || metaOf(st.s.data, id).Storage == "" {
		return
	}
	st.tmu.Lock()
	defer st.tmu.Unlock()
	if t := st.timers[id]; t != nil {
		t.Stop()
	}
	st.timers[id] = time.AfterFunc(st.delay, func() { _ = st.keep(id, "") })
}

func (st *storage) status(id string) keepStatus {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	return st.last[id]
}

// keep keeps the app in its storage (or in folder, when given) as it is now,
// unless the newest kept there is the same.
func (st *storage) keep(id, folder string) error {
	if folder == "" {
		folder = metaOf(st.s.data, id).Storage
	}
	if folder == "" {
		return nil
	}
	st.mu.Lock()
	err := st.keepIn(id, folder)
	st.mu.Unlock()
	st.tmu.Lock()
	st.last[id] = keepStatus{At: time.Now().UTC(), Error: errText(err)}
	st.tmu.Unlock()
	return err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (st *storage) keepIn(id, folder string) error {
	app, ok := st.s.installed(id)
	if !ok {
		return errors.New("no such app")
	}
	p, err := openFolder(folder)
	if err != nil {
		return err
	}
	defer func() { _ = p.close() }()
	base := "WebApps/" + id
	k := keptApp{App: id, Name: app.Name, Version: app.Version, Revision: head(st.s.data, id),
		At: time.Now().UTC(), Computer: st.computer, Files: map[string]string{}}
	if err := st.add(p, base, appDir(st.s.data, id), k.Files); err != nil {
		return err
	}
	folders := map[string]string{}
	if err := st.add(p, base, filepath.Join(st.s.data, "folders", id), folders); err != nil {
		return err
	}
	if len(folders) > 0 {
		k.Folders = folders
	}
	if doc := filepath.Join(st.s.data, "state", id+".json"); fileExists(doc) {
		one := map[string]string{}
		if err := st.addFile(p, base, doc, "document", one); err != nil {
			return err
		}
		k.Document = one["document"]
	}
	list, err := keptList(p, base)
	if err != nil {
		return err
	}
	if len(list) > 0 {
		if newest, err := readKept(p, base, list[0].Name()); err == nil && newest.same(k) {
			return nil
		}
	}
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	if err := p.write(base+"/kept/"+k.At.Format("20060102T150405Z")+"-"+st.computer+".json", b); err != nil {
		return err
	}
	return st.tidy(p, base, list)
}

// add stores every file below dir, by its path below dir, but .git, which says
// where the app's versions are on this computer.
func (st *storage) add(p place, base, dir string, into map[string]string) error {
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || file == filepath.Join(dir, ".git") {
			return err
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		return st.addFile(p, base, file, filepath.ToSlash(rel), into)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// addFile stores one file, unless the place has it already.
func (st *storage) addFile(p place, base, file, name string, into map[string]string) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if was, ok := st.sums[file]; ok && was.size == info.Size() && was.mod.Equal(info.ModTime()) &&
		p.has(base+"/files/"+was.sum[:2]+"/"+was.sum) {
		into[name] = was.sum
		return nil
	}
	f, err := os.Open(file) //nolint:gosec // a file of the app's own, in the shell's data folder
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sum, err := p.put(base+"/files", f)
	if err != nil {
		return err
	}
	st.sums[file] = fileSum{size: info.Size(), mod: info.ModTime(), sum: sum}
	into[name] = sum
	return nil
}

// tidy removes what this computer kept beyond the newest, and then the files
// nothing lists any more that are old enough not to be another computer's,
// still on its way.
func (st *storage) tidy(p place, base string, list []fs.DirEntry) error {
	mine := 1 // the one just kept
	removed := false
	for _, e := range list {
		if !strings.HasSuffix(e.Name(), "-"+st.computer+".json") {
			continue
		}
		if mine++; mine > keepNewest {
			if err := p.remove(base + "/kept/" + e.Name()); err != nil {
				return err
			}
			removed = true
		}
	}
	if !removed {
		return nil
	}
	used := map[string]bool{}
	list, err := keptList(p, base)
	if err != nil {
		return err
	}
	for _, e := range list {
		k, err := readKept(p, base, e.Name())
		if err != nil {
			used = nil // one that can't be read now may list anything: remove nothing
			break
		}
		for _, sum := range k.Files {
			used[sum] = true
		}
		for _, sum := range k.Folders {
			used[sum] = true
		}
		used[k.Document] = true
	}
	if used == nil {
		return nil
	}
	dirs, err := p.list(base + "/files")
	if err != nil {
		return err
	}
	for _, d := range dirs {
		files, err := p.list(base + "/files/" + d.Name())
		if err != nil {
			return err
		}
		for _, f := range files {
			if !sumName.MatchString(f.Name()) || used[f.Name()] {
				continue
			}
			if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > removeAfter {
				if err := p.remove(base + "/files/" + d.Name() + "/" + f.Name()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// keptList is every time the app was kept in the place, the newest first.
func keptList(p place, base string) ([]fs.DirEntry, error) {
	all, err := p.list(base + "/kept")
	if err != nil {
		return nil, err
	}
	list := slices.DeleteFunc(all, func(e fs.DirEntry) bool { return !keptName.MatchString(e.Name()) })
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(b.Name(), a.Name()) })
	return list, nil
}

func readKept(p place, base, name string) (keptApp, error) {
	var k keptApp
	b, err := p.read(base + "/kept/" + name)
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	return k, err
}

// kept is every time the app was kept in its storage, the newest first.
func (st *storage) kept(id string) ([]keptView, error) {
	folder := metaOf(st.s.data, id).Storage
	if folder == "" {
		return []keptView{}, nil
	}
	p, err := openFolder(folder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.close() }()
	base := "WebApps/" + id
	list, err := keptList(p, base)
	if err != nil {
		return nil, err
	}
	out := []keptView{}
	for _, e := range list {
		if k, err := readKept(p, base, e.Name()); err == nil {
			out = append(out, keptView{Name: e.Name(), At: k.At, Computer: k.Computer, Files: len(k.Files) + len(k.Folders),
				Here: k.Computer == st.computer})
		}
	}
	return out, nil
}

// bringBack puts the app back as it was kept at name: its files (as a revision
// of its own, so going back from it is one step), its document and its
// folders. The app as it is now is kept first.
func (st *storage) bringBack(id, name string) (string, error) {
	folder := metaOf(st.s.data, id).Storage
	if folder == "" || !keptName.MatchString(name) {
		return "", errors.New("no such time it was kept")
	}
	if err := st.keep(id, ""); err != nil {
		return "", err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	p, err := openFolder(folder)
	if err != nil {
		return "", err
	}
	defer func() { _ = p.close() }()
	base := "WebApps/" + id
	k, err := readKept(p, base, name)
	if err != nil {
		return "", errors.New("no such time it was kept")
	}
	all := slices.Concat(slices.Collect(maps.Values(k.Files)), slices.Collect(maps.Values(k.Folders)))
	if k.Document != "" {
		all = append(all, k.Document)
	}
	for _, sum := range all {
		if !sumName.MatchString(sum) || !p.has(base+"/files/"+sum[:2]+"/"+sum) {
			return "", errNotHere
		}
	}
	for rel := range maps.Keys(k.Folders) {
		if folderOf, _, _ := strings.Cut(rel, "/"); !filepath.IsLocal(filepath.FromSlash(rel)) || !folderName.MatchString(folderOf) {
			return "", fmt.Errorf("a file outside the app: %s", rel)
		}
	}
	for rel := range maps.Keys(k.Files) {
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return "", fmt.Errorf("a file outside the app: %s", rel)
		}
	}

	// The document and the folders, each written whole beside its own and swapped in.
	folders := filepath.Join(st.s.data, "folders", id)
	if err := os.MkdirAll(filepath.Dir(folders), 0o700); err != nil {
		return "", err
	}
	if err := unpack(p, base, k.Folders, folders+".restoring"); err != nil {
		return "", err
	}
	if err := swapIn(folders+".restoring", folders); err != nil {
		return "", err
	}
	if doc := st.s.state(id); doc != nil {
		doc.mu.Lock()
		if k.Document == "" {
			err = os.Remove(doc.file)
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else {
			err = unpack(p, base, map[string]string{filepath.Base(doc.file): k.Document}, doc.file+".restoring")
			if err == nil {
				err = os.Rename(filepath.Join(doc.file+".restoring", filepath.Base(doc.file)), doc.file)
			}
			_ = os.RemoveAll(doc.file + ".restoring")
		}
		doc.mu.Unlock()
		if err != nil {
			return "", err
		}
	}

	// The app's own files, as a revision.
	revMu.Lock()
	defer revMu.Unlock()
	if _, err := commitLocked(st.s.data, id, "Before going back"); err != nil {
		return "", err
	}
	dest := appDir(st.s.data, id)
	if err := unpack(p, base, k.Files, dest+".restoring"); err != nil {
		return "", err
	}
	if err := swapIn(dest+".restoring", dest); err != nil {
		return "", err
	}
	return commitLocked(st.s.data, id, "From the folder: "+k.At.Format(time.RFC3339))
}

// unpack writes the files listed, from the place, into a new folder at to.
func unpack(p place, base string, files map[string]string, to string) error {
	_ = os.RemoveAll(to)
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for rel, sum := range files {
		dest := filepath.Join(to, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // an app's folders hold its page, served as web files
			_ = os.RemoveAll(to)
			return err
		}
		r, err := p.open(base + "/files/" + sum[:2] + "/" + sum)
		if err == nil {
			err = writeFile(dest, r)
			_ = r.Close()
		}
		if err != nil {
			_ = os.RemoveAll(to)
			return err
		}
	}
	return nil
}

func fileExists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

// ------------------------------------------------------------ places ---

// storagePlace is a folder found on this computer that the person may know by
// its kind: a cloud's folder, or their documents.
type storagePlace struct {
	Kind string `json:"kind"` // icloud | google | onedrive | dropbox | box | jottacloud | nextcloud | documents | cloud
	Name string `json:"name"` // the cloud's own name for it, when there is one
	Path string `json:"path"`
}

// places are the folders found here that clouds keep in step, and the person's documents.
func places() []storagePlace {
	home, err := os.UserHomeDir()
	if err != nil {
		return []storagePlace{}
	}
	out := []storagePlace{}
	isDir := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	add := func(kind, name, p string) {
		if isDir(p) && !slices.ContainsFunc(out, func(x storagePlace) bool { return x.Path == p }) {
			out = append(out, storagePlace{Kind: kind, Name: name, Path: p})
		}
	}
	add("icloud", "", filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs"))
	add("icloud", "", filepath.Join(home, "iCloudDrive"))
	// macOS keeps every other cloud's folder in ~/Library/CloudStorage, one per account.
	clouds, _ := os.ReadDir(filepath.Join(home, "Library", "CloudStorage"))
	for _, c := range clouds {
		dir := filepath.Join(home, "Library", "CloudStorage", c.Name())
		provider, account, _ := strings.Cut(c.Name(), "-")
		kind := cloudKind(provider)
		if kind != "google" {
			if kind == "cloud" {
				account = provider // a cloud known here only by its own name
			}
			add(kind, account, dir)
			continue
		}
		// Google Drive's account folder holds My Drive and the shared drives, by names in the person's language.
		inside, _ := os.ReadDir(dir)
		for _, d := range inside {
			if d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
				add("google", d.Name(), filepath.Join(dir, d.Name()))
			}
		}
	}
	// Elsewhere, a cloud's folder is in the home folder: "OneDrive - Company", "Dropbox", "Jottacloud".
	others, _ := os.ReadDir(home)
	for _, d := range others {
		name := d.Name()
		provider, account, _ := strings.Cut(name, " - ")
		if kind := cloudKind(provider); d.IsDir() && kind != "cloud" && kind != "google" {
			add(kind, account, filepath.Join(home, name))
		}
	}
	// Google Drive on Windows is a drive of its own.
	if filepath.Separator == '\\' {
		for c := 'D'; c <= 'Z'; c++ {
			add("google", "My Drive", string(c)+`:\My Drive`)
		}
	}
	add("documents", "", filepath.Join(home, "Documents"))
	return out
}

func cloudKind(provider string) string {
	switch strings.ToLower(provider) {
	case "googledrive":
		return "google"
	case "onedrive":
		return "onedrive"
	case "dropbox":
		return "dropbox"
	case "box":
		return "box"
	case "jottacloud", "jotta":
		return "jottacloud"
	case "nextcloud":
		return "nextcloud"
	}
	return "cloud"
}

// ------------------------------------------------------------ routes ---

func (s *shell) storageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /shell/apps/{id}/storage", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		out := map[string]any{"folder": metaOf(s.data, app.ID).Storage, "places": places(), "computer": s.storage.computer}
		if last := s.storage.status(app.ID); !last.At.IsZero() {
			out["last"] = last
		}
		kept, err := s.storage.kept(app.ID)
		if err != nil {
			out["error"] = err.Error()
		}
		out["kept"] = kept
		writeJSON(w, 200, out)
	})))
	mux.HandleFunc("PUT /shell/apps/{id}/storage", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		var body struct {
			Folder *string `json:"folder"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil || body.Folder == nil {
			writeJSON(w, 400, map[string]any{"error": `the body is {"folder": "<a folder>" | ""}`})
			return
		}
		folder := strings.TrimSpace(*body.Folder)
		if folder != "" {
			folder = filepath.Clean(folder)
			// It is kept there once before it is the app's storage: a folder it can't be kept in isn't one.
			if err := s.storage.keep(app.ID, folder); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
		}
		if err := setMeta(s.data, app.ID, func(m *appMeta) { m.Storage = folder }); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"folder": folder})
	})))
	mux.HandleFunc("POST /shell/apps/{id}/storage/back", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.changeable(w, r)
		if !ok {
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		hash, err := s.storage.bringBack(app.ID, body.Name)
		switch {
		case errors.Is(err, errNotHere):
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		case err != nil:
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.reinstalled(app.ID) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		s.note(activity{Kind: "app", App: app.ID, Text: "Brought " + app.Name + " back from its folder"})
		s.storage.changed(app.ID)
		writeJSON(w, 200, map[string]any{"revision": hash})
	})))
}
