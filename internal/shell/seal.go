package shell

// Sealed apps: a locked app runs only as it was locked. As an app is locked,
// by the person or by its maker (app.json "editable": false, as it is
// installed), the shell keeps the SHA-256 of each of its files; it serves
// the app while they are as they were, and refuses its page once one was
// changed, taken away or added outside WebApps: a page anyone opens from the
// folder in some browser runs there, but not in WebApps. An app its maker
// locked stays locked: the person can't unlock or copy it, and only what
// comes after it where it came from replaces it. The sums are kept in the
// data folder, beside the app: they stop a change by hand, by an agent or by
// another program, not someone who changes both.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// errMakerLocked: an app its maker keeps as it is.
var errMakerLocked = errors.New("its maker keeps this app as it is: it can't be changed or unlocked, and only what comes after it where it came from replaces it; install another beside it instead")

func sealFile(data, id string) string { return filepath.Join(data, "seals", id+".json") }

// filesOf is each file of the app in dir, by its slash path: its dot files
// and folders (its versions) left out, as a package does.
func filesOf(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	return out, err
}

// sumsOf is the SHA-256 of each file of the app in dir, by its slash path.
func sumsOf(dir string) (map[string]string, error) {
	files, err := filesOf(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, rel := range files {
		if out[rel], err = hashFile(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // a file of an app the shell keeps
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// seal keeps the sums of the app id as it is now.
func seal(data, id string) error {
	sums, err := sumsOf(appDir(data, id))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(sums, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(sealFile(data, id)), 0o700); err != nil {
		return err
	}
	return writeAtomic(sealFile(data, id), b)
}

func unseal(data, id string) error {
	if err := os.Remove(sealFile(data, id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// sealAsMade locks the app just installed as its maker says (editable:
// false), or, once its maker no longer says so, unlocks it; one the person
// locked is sealed again as it is now.
func sealAsMade(data string, app AppInfo) error {
	byMaker := app.Editable != nil && !*app.Editable
	m := metaOf(data, app.ID)
	switch {
	case byMaker:
		if err := setMeta(data, app.ID, func(m *appMeta) { m.Locked, m.Maker = true, true }); err != nil {
			return err
		}
		return seal(data, app.ID)
	case m.Maker:
		if err := setMeta(data, app.ID, func(m *appMeta) { m.Locked, m.Maker = false, false }); err != nil {
			return err
		}
		return unseal(data, app.ID)
	case m.Locked:
		return seal(data, app.ID)
	}
	return nil
}

// replaceable says whether the installed app id may be replaced by what
// came from src: not one the person locked; one its maker locked only by
// what comes after it where it came from.
func replaceable(data, id string, src *source) error {
	m := metaOf(data, id)
	switch {
	case !m.Locked:
		return nil
	case m.Maker && m.Source != nil && src != nil && *src == *m.Source:
		return nil
	case m.Maker:
		return errMakerLocked
	}
	return errLocked
}

// seals checks sealed apps' files, each summed again only once it changed.
type seals struct {
	mu   sync.Mutex
	sums map[string]fileSum // by file (storage.go's kind)
}

func (c *seals) sum(p string, st os.FileInfo) (string, error) {
	c.mu.Lock()
	k, ok := c.sums[p]
	c.mu.Unlock()
	if ok && k.size == st.Size() && k.mod.Equal(st.ModTime()) {
		return k.sum, nil
	}
	sum, err := hashFile(p)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if c.sums == nil {
		c.sums = map[string]fileSum{}
	}
	c.sums[p] = fileSum{size: st.Size(), mod: st.ModTime(), sum: sum}
	c.mu.Unlock()
	return sum, nil
}

func readSums(data, id string) map[string]string {
	b, err := os.ReadFile(sealFile(data, id))
	if err != nil {
		return nil
	}
	var sums map[string]string
	if json.Unmarshal(b, &sums) != nil {
		return map[string]string{} // a seal no one can read: nothing is as it was
	}
	return sums
}

// changed says whether the locked app id was changed since it was sealed:
// its file rel, or, for its page ("" or a folder's), any of it. One locked
// before seals were kept is sealed as it is now.
func (s *shell) changed(id, rel string) bool {
	if !metaOf(s.data, id).Locked {
		return false
	}
	sums := readSums(s.data, id)
	if sums == nil {
		_ = seal(s.data, id)
		return false
	}
	dir := appDir(s.data, id)
	is := func(rel string) bool {
		want, listed := sums[rel]
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return true
		}
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))) //nolint:gosec // G703: rel is a path in the app's folder (servedPath cleans it; IsLocal above)
		if err != nil {
			return listed // a file of its gone; one it never had is a 404
		}
		if st.IsDir() {
			return false
		}
		if !listed {
			return true // a file added
		}
		got, err := s.seals.sum(filepath.Join(dir, filepath.FromSlash(rel)), st)
		return err != nil || got != want
	}
	if rel != "" && !strings.HasSuffix(rel, "/") {
		return is(rel)
	}
	now, err := filesOf(dir)
	if err != nil || len(now) != len(sums) {
		return true
	}
	return slices.ContainsFunc(now, is)
}

// servedPath is the file of an app's an address asks for: "" or a folder's
// own path ending in "/" for a page.
func servedPath(urlPath, id string) string {
	rel := strings.TrimPrefix(urlPath, "/apps/"+id+"/")
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if rel == "" || strings.HasSuffix(rel, "/") {
		if clean == "" {
			return ""
		}
		return clean + "/"
	}
	return clean
}

// refuseChanged answers for an app changed outside WebApps: its page says so,
// in the person's language.
func refuseChanged(w http.ResponseWriter, r *http.Request) {
	text := "This app was changed outside WebApps, so WebApps doesn't run it. Install it again from where it came."
	switch lang := strings.ToLower(r.Header.Get("Accept-Language")); {
	case strings.HasPrefix(lang, "nn"):
		text = "Denne appen vart endra utanfor WebApps, så WebApps køyrer han ikkje. Installer han på nytt frå der han kom frå."
	case strings.HasPrefix(lang, "nb"), strings.HasPrefix(lang, "no"):
		text = "Denne appen ble endret utenfor WebApps, så WebApps kjører den ikke. Installer den på nytt fra der den kom fra."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">`+
		`<body style="font:16px system-ui,sans-serif;margin:2rem;max-width:36rem;line-height:1.5"><p>`+text+`</p></body>`)
}
