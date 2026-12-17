package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"unicode/utf8"
)

// Only the local owner can edit source here. Never resolve a path outside
// the current package, or write on top of an intervening change.
type sourceVersion struct {
	installation string
	fingerprint  string
}

const sourcePreviewLimit = 8 << 20

var errSourceChanged = errors.New("the app changed, reload before saving")

func (s *shell) sourceFiles(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Context().Value(deviceKey{}) != nil || !appID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	versions := r.Header.Values("X-WebApps-Installation")
	if len(versions) != 1 {
		writeJSON(w, 409, map[string]string{"error": errSourceChanged.Error()})
		return
	}
	if r.Method != http.MethodPost {
		lockedReply(w, revMu.RLocker(), func() (int, any) {
			if code, reason := s.checkEditor(r, id); code != 0 {
				return code, reason
			}
			if metaOf(s.data, id).Locked {
				return 403, errLocked
			}
			version, files := s.sourceSnapshot(id)
			if files == nil {
				return 404, errSourceChanged
			}
			out := map[string]any{"fingerprint": version, "paths": slices.Sorted(maps.Keys(files))}
			if path := r.URL.Query().Get("path"); path != "" {
				if _, err := inApp(path); err != nil || files[path] == "" {
					return 404, errors.New("no such file")
				}
				b, err := readConfined(appDir(s.data, id), path, sourcePreviewLimit)
				if errors.Is(err, errFileTooLarge) {
					out["large"] = true
					return 200, out
				}
				hash := sha256.Sum256(b)
				if err != nil || hex.EncodeToString(hash[:]) != files[path] {
					return 409, errSourceChanged
				}
				if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
					out["binary"] = true
				} else {
					out["text"] = string(b)
				}
			}
			return 200, out
		})
		return
	}
	var body struct {
		Fingerprint string
		Edits       map[string]any
		Approved    string
	}
	if !readObject(w, r, maxPackage, &body) {
		return
	}
	files, remove, err := decodeEdits(body.Edits)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "expected file edits"})
		return
	}
	for key := range body.Edits {
		if key != "files" && key != "remove" {
			writeJSON(w, 400, map[string]string{"error": "unexpected edit field"})
			return
		}
	}
	editor := appEditor{owner: &sourceVersion{installation: versions[0], fingerprint: body.Fingerprint}}
	if body.Approved != "" {
		digest, err := hex.DecodeString(body.Approved)
		if err != nil || len(digest) != sha256.Size {
			writeJSON(w, 400, map[string]string{"error": "invalid approval"})
			return
		}
		editor.approved = &networkChange{app: id, manifest: [sha256.Size]byte(digest)}
	}
	app, rev, err := s.deploy(editor, id, false, files, remove, "Creator")
	var change *networkChange
	switch {
	case errors.As(err, &change):
		writeJSON(w, 200, map[string]any{"review": change.display(), "digest": hex.EncodeToString(change.manifest[:])})
	case err != nil:
		code := 400
		if errors.Is(err, errSourceChanged) || errors.Is(err, errBusy) {
			code = 409
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
	default:
		if rev != "" {
			s.storage.changed(id)
			s.note(activity{Kind: "app", App: id, Text: "Creator changed " + app.Name})
		}
		writeJSON(w, 200, map[string]string{"revision": rev})
	}
}
