package shell

// An app's one JSON document, kept in a file. It has a revision (its ETag): a
// save names the revision it replaces (If-Match) and is refused (412) when
// another save came first.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

// maxState is the largest document a save may write.
const maxState = 64 << 20

type appState struct {
	mu    sync.Mutex
	file  string
	saved func() // after each save
}

// read is the document and its revision: null before anything was saved.
func (s *appState) read() ([]byte, string, error) {
	b, err := os.ReadFile(s.file)
	if os.IsNotExist(err) {
		b, err = []byte("null"), nil
	}
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, `"` + hex.EncodeToString(sum[:16]) + `"`, nil
}

func (s *appState) get(w http.ResponseWriter) {
	s.mu.Lock()
	b, rev, err := s.read()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", rev)
	_, _ = w.Write(b)
}

func (s *appState) put(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxState))
	if err != nil || !json.Valid(b) {
		writeJSON(w, 400, map[string]any{"error": "the document must be JSON, at most 64 MiB"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, rev, err := s.read()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if r.Header.Get("If-Match") != rev {
		writeJSON(w, 412, map[string]any{"error": "the document changed since that revision"})
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.file), ".state-*")
	if err == nil {
		_, err = tmp.Write(b)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), s.file)
		}
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	_, rev, _ = s.read()
	if s.saved != nil {
		s.saved()
	}
	w.Header().Set("ETag", rev)
	w.WriteHeader(204)
}
