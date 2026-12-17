package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Keep all opens relative to the directory handle. A public file may not
// name a hidden entry or a symlink, even one pointing inside the app.
func confinedRoot(dir string) (*os.Root, error) {
	st, err := os.Lstat(dir) //nolint:gosec // inspect the directory itself before opening a root and verifying its identity
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fs.ErrPermission
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	now, err := root.Stat(".")
	if err != nil || !os.SameFile(st, now) {
		_ = root.Close()
		return nil, fs.ErrPermission
	}
	return root, nil
}

func appFile(root *os.Root, rel string) (*os.File, error) {
	if dotted(rel) {
		return nil, fs.ErrPermission
	}
	return treeFile(root, rel)
}

func treeFile(root *os.Root, rel string) (*os.File, error) {
	if !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:") {
		return nil, fs.ErrPermission
	}
	var p string
	var st fs.FileInfo
	for part := range strings.SplitSeq(rel, "/") {
		p = filepath.Join(p, part)
		var err error
		st, err = root.Lstat(p)
		if err != nil {
			return nil, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, fs.ErrPermission
		}
	}
	if st == nil || !st.Mode().IsRegular() {
		return nil, fs.ErrPermission
	}
	f, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(st, now) {
		_ = f.Close()
		return nil, fs.ErrPermission
	}
	return f, nil
}

// The user may choose the profile directory. Its credentials and grants
// must be regular files there, including when recovering a failed save.
func readProfileFile(file string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return readRegular(root, filepath.Base(file), -1)
}

func readAppFile(dir, rel string) ([]byte, error) {
	if dotted(rel) {
		return nil, fs.ErrPermission
	}
	return readConfined(dir, rel, -1)
}

// Stored app data, session markers and device grants may not use a
// symlink for either the directory itself or an entry inside it.
var errFileTooLarge = errors.New("file is too large")

// readLimit reads r to its end, or fails if it holds more than limit bytes.
func readLimit(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, errFileTooLarge
	}
	return b, err
}

func readStored(file string, limit int64) ([]byte, error) {
	return readConfined(filepath.Dir(file), filepath.Base(file), limit)
}

func readConfined(dir, rel string, limit int64) ([]byte, error) {
	root, err := confinedRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return readRegular(root, rel, limit)
}

func readRegular(root *os.Root, rel string, limit int64) ([]byte, error) {
	f, err := treeFile(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if limit < 0 {
		return io.ReadAll(f)
	}
	return readLimit(f, limit)
}

func writeStored(file string, b []byte) error {
	root, err := confinedRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return atomicUpload(root, filepath.Base(file), bytes.NewReader(b))
}

// Locked bytes are checked in memory. Never reopen a checked file by path.
func (s *shell) serveAppFile(w http.ResponseWriter, r *http.Request, id string) {
	if app, known := s.origin(r); !known || app != id {
		http.NotFound(w, r)
		return
	}
	// A staged revision may still roll back. Hold the publication
	// barrier until the validated bytes or open file are pinned, never
	// while streaming the response to a slow reader.
	revMu.RLock()
	release := sync.OnceFunc(revMu.RUnlock)
	defer release()
	rel := servedPath(r.URL.Path, id)
	dir := appDir(s.data, id)
	if rel == "" || strings.HasSuffix(rel, "/") {
		rel += "index.html"
	}
	root, err := confinedRoot(dir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = root.Close() }()
	if !dotted(rel) && fs.ValidPath(rel) {
		if st, err := root.Lstat(rel); err == nil && st.IsDir() {
			w.Header().Set("Location", "./"+url.PathEscape(filepath.Base(rel))+"/")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
	}
	f, err := appFile(root, rel)
	if err != nil {
		if readSums(s.data, id)[rel] != "" {
			refuseChanged(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	defer func() { _ = f.Close() }()
	app, ok := s.verifiedApp(id)
	if !ok {
		refuseChanged(w, r)
		return
	}
	if sandboxed(app, "/apps/"+id+"/"+rel) {
		h := w.Header()
		fa := "'self'"
		if home, _ := r.Context().Value(framerKey{}).(string); home != "" {
			fa += " " + home
		}
		h.Set("Content-Security-Policy", "sandbox allow-scripts allow-pointer-lock; frame-ancestors "+fa)
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	}
	s.appPolicy(w.Header(), r, id)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var content io.ReadSeeker = f
	if metaOf(s.data, id).Locked {
		b, err := io.ReadAll(f)
		sum := sha256.Sum256(b)
		if err != nil || hex.EncodeToString(sum[:]) != readSums(s.data, id)[rel] {
			refuseChanged(w, r)
			return
		}
		content = bytes.NewReader(b)
	}
	release()
	http.ServeContent(w, r, rel, time.Time{}, content)
}

func atomicUpload(root *os.Root, p string, r io.Reader) error {
	return uploadIf(root, p, r, nil)
}

var errUploadRevoked = errors.New("upload permission changed")

func uploadIf(root *os.Root, p string, r io.Reader, allowed func() bool) error {
	if err := root.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(p), ".writing-"+randID())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	err = errors.Join(err, f.Close())
	if err == nil && allowed != nil && !allowed() {
		err = errUploadRevoked
	}
	if err == nil {
		err = root.Rename(tmp, p)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// Require the same readable entry page the server would open before
// replacing the files of an existing app.
func entryPage(dir string) error {
	root, err := confinedRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := appFile(root, "index.html")
	if err != nil {
		return errors.New("the app needs a readable index.html")
	}
	return f.Close()
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
