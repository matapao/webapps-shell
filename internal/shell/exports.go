package shell

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
)

// A public visitor may trigger an export. Keep a fixed number of small,
// immutable packages and bound the number of simultaneous temporary files.
// Each entry is identified by the actual file contents, including uncommitted edits.
const (
	maxCachedPackage = 4 << 20
	maxCachedApps    = 8
	maxServing       = 4
)

type packageCache struct {
	active  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	entries []cachedPackage
}

type cachedPackage struct {
	files map[string]string
	sum   string
	data  []byte
}

var errPackageBusy = errors.New("too many package requests")
var errPackageChanged = errors.New("app files changed")

type packageWriter struct {
	w    io.Writer
	left int64
}

func (w *packageWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.left {
		return 0, errors.New("package is too large")
	}
	n, err := w.w.Write(b)
	w.left -= int64(n)
	return n, err
}

// scanPackage hashes exactly the bytes sent to the ZIP writer. Passing nil
// checks the source and cache key without compressing the files.
func scanPackage(root *os.Root, w io.Writer) (map[string]string, error) {
	var z *zip.Writer
	if w != nil {
		z = zip.NewWriter(&packageWriter{w: w, left: maxPackage})
	}
	left := int64(maxExpanded)
	sums := map[string]string{}
	entries := 0
	err := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		entries++
		if entries > maxAppEntries {
			return errors.New("too many package entries")
		}
		if d.IsDir() {
			return nil
		}
		f, err := appFile(root, rel)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() > left {
			return errors.New("app is too large")
		}
		h := sha256.New()
		var out io.Writer = h
		if z != nil {
			hdr := &zip.FileHeader{Name: rel, Method: zip.Deflate, Modified: packDate}
			hdr.SetMode(0644)
			entry, err := z.CreateHeader(hdr)
			if err != nil {
				return err
			}
			out = io.MultiWriter(h, entry)
		}
		n, err := io.Copy(out, io.LimitReader(f, left+1))
		if err != nil {
			return err
		}
		if n > left || n != info.Size() {
			return errPackageChanged
		}
		left -= n
		sums[rel] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if z != nil {
		err = z.Close()
	}
	return sums, err
}

// A cache hit must satisfy the current seal, too. Refuse an orphaned seal or
// a manifest different from the one whose ID and version were approved.
func (s *shell) matchesExport(app AppInfo, files map[string]string) bool {
	if files["app.json"] != hex.EncodeToString(app.manifestSum[:]) {
		return false
	}
	if metaOf(s.data, app.ID).Locked {
		return maps.Equal(files, readSums(s.data, app.ID))
	}
	_, err := os.Lstat(sealFile(s.data, app.ID))
	return errors.Is(err, fs.ErrNotExist)
}

// Hold one slot until the reader is done. No bytes are exposed before the
// compressed bytes and every source digest have passed their checks.
func (s *shell) exportPackage(app AppInfo, use func(io.ReadSeeker, string)) error {
	c := &s.exports
	c.once.Do(func() { c.active = make(chan struct{}, maxServing) })
	select {
	case c.active <- struct{}{}:
		defer func() { <-c.active }()
	default:
		return errPackageBusy
	}
	c.mu.Lock()
	reader, sum, cleanup, err := s.preparePackage(app)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	defer cleanup()
	use(reader, sum)
	return nil
}

func (s *shell) preparePackage(app AppInfo) (io.ReadSeeker, string, func(), error) {
	root, err := confinedRoot(appDir(s.data, app.ID))
	if err != nil {
		return nil, "", nil, err
	}
	defer func() { _ = root.Close() }()
	files, err := scanPackage(root, nil)
	if err != nil {
		return nil, "", nil, err
	}
	if !s.matchesExport(app, files) {
		return nil, "", nil, errPackageChanged
	}
	c := &s.exports
	for _, entry := range c.entries {
		if maps.Equal(entry.files, files) {
			return bytes.NewReader(entry.data), entry.sum, func() {}, nil
		}
	}
	tmp, err := os.CreateTemp("", "webapps-export-*")
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	keep := false
	defer func() {
		if !keep {
			cleanup()
		}
	}()
	hash := sha256.New()
	actual, err := scanPackage(root, io.MultiWriter(tmp, hash))
	if err != nil {
		return nil, "", nil, err
	}
	if !maps.Equal(files, actual) || !s.matchesExport(app, actual) {
		return nil, "", nil, errPackageChanged
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, "", nil, err
	}
	if _, err = tmp.Seek(0, io.SeekStart); err != nil {
		return nil, "", nil, err
	}
	if size > maxCachedPackage {
		keep = true
		return tmp, sum, cleanup, nil
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(tmp, b); err != nil {
		return nil, "", nil, err
	}
	if len(c.entries) == maxCachedApps {
		copy(c.entries, c.entries[1:])
		c.entries = c.entries[:len(c.entries)-1]
	}
	c.entries = append(c.entries, cachedPackage{files: files, sum: sum, data: b})
	return bytes.NewReader(b), sum, func() {}, nil
}

func exportError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPackageBusy) {
		http.Error(w, "try again later", http.StatusServiceUnavailable)
		return
	}
	http.Error(w, "package unavailable", http.StatusConflict)
}
