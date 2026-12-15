package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Hash the session and its full audience. An app may resume only sessions
// the runtime reported to that app, even after WebApps restarts.
func (ts *turns) sessionFile(spec turnSpec, id string) string {
	keys := []string{spec.Runtime, spec.App, spec.Folder, spec.Make, id}
	if ts.s.profile != "" {
		keys = append(keys, ts.s.profile)
	}
	app := spec.App
	if spec.Make != "" {
		app = spec.Make
	}
	if gen := metaOf(ts.s.data, app).Installation; gen != "" {
		keys = append(keys, gen)
	}
	b, _ := json.Marshal(keys)
	h := sha256.Sum256(b)
	return filepath.Join(ts.s.data, "sessions", hex.EncodeToString(h[:]))
}

func (ts *turns) ownsSession(spec turnSpec) bool {
	b, err := readStored(ts.sessionFile(spec, spec.Session), 1)
	return err == nil && string(b) == "1"
}

func (ts *turns) rememberSession(spec turnSpec, id string) bool {
	if id == "" {
		return false
	}
	file := ts.sessionFile(spec, id)
	return os.MkdirAll(filepath.Dir(file), 0700) == nil && writeStored(file, []byte("1")) == nil
}
