package shell

// An app's one JSON document, kept in a file. It has a revision (its ETag): a
// save names the revision it replaces (If-Match) and is refused (412) when
// another save came first.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
)

// maxState is the largest document a save may write.
const maxState = 64 << 20

type appState struct {
	mu      sync.Mutex
	file    string
	retired bool   // the app was replaced while a request still held this handle
	saved   func() // after each save
}

// read is the document and its revision: null before anything was saved.
func (s *appState) read() ([]byte, string, error) {
	if s.retired {
		return nil, "", errStale
	}
	b, err := readStored(s.file, maxState)
	if os.IsNotExist(err) {
		b, err = []byte("null"), nil
	}
	if err != nil {
		return nil, "", err
	}
	return b, documentETag(b), nil
}

func documentETag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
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
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// State is served only as JSON.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	_, _ = w.Write(b)
}

func (s *shell) putState(w http.ResponseWriter, r *http.Request) {
	st := s.state(r.PathValue("id"))
	if st == nil {
		http.NotFound(w, r)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxState))
	if err != nil || !json.Valid(b) {
		writeJSON(w, 400, map[string]any{"error": "the document must be JSON, at most 64 MiB"})
		return
	}
	if !s.mayWrite(w, r) {
		return
	}
	rev, status, err := st.write(b, r.Header.Get("If-Match"))
	if err != nil {
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("ETag", rev)
	w.WriteHeader(204)
}

// errStale is a save over a revision that is no longer the document's.
var errStale = errors.New("the document changed since that revision")

// write saves b, JSON, over the revision ifMatch, and says the new revision;
// or the status that says why not (412: another save came first).
func (s *appState) write(b []byte, ifMatch string) (string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, rev, err := s.read()
	if err != nil {
		return "", 500, err
	}
	if ifMatch != rev {
		return "", 412, errStale
	}
	if err := writeStored(s.file, b); err != nil {
		return "", 500, err
	}
	if s.saved != nil {
		s.saved()
	}
	return documentETag(b), 204, nil
}
