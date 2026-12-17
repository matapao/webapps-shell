package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type restoreRequest struct {
	Name string `json:"name"`
	Copy string `json:"copy,omitempty"`
}

func (s *shell) restoreBackup(review bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body restoreRequest
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		s.editUnlockedApp(w, r, func(app AppInfo) (int, any) {
			if !review && body.Copy == "" {
				access := s.appAccess(app.ID)
				if s.turns.inUseLocked(app.ID) || !access.TryLock() {
					return http.StatusConflict, errBusy
				}
				defer access.Unlock()
			}
			got, err := s.storage.restore(app.ID, body, review)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, errNotHere) || errors.Is(err, errChanged) {
					code = http.StatusConflict
				}
				return code, err
			}
			if review {
				return 200, map[string]any{"name": got.app.Name, "reaches": got.reaches, "digest": got.digest}
			}
			s.note(activity{Kind: "app", App: got.app.ID, Text: "Brought " + got.app.Name + " back from its folder"})
			s.storage.changed(got.app.ID)
			return 200, map[string]any{"revision": got.revision, "id": got.app.ID}
		})
	}
}

type restored struct {
	app              AppInfo
	reaches          []string
	digest, revision string
}

// Validate the index and the full set of paths before staging any content.
// Review and restore share this check, even though review reads just app.json.
func (k keptApp) validate(p *folderPlace, id string) error {
	if k.App != id || len(k.Files) == 0 || len(k.Files)+len(k.Folders) > maxAppEntries {
		return errors.New("the snapshot does not belong to this app or is too large")
	}
	if err := validateKeptFolders(k.Folders); err != nil {
		return err
	}
	has := func(sum string) bool { return sumName.MatchString(sum) && p.has(blob(sum)) }
	if k.Document != "" && !has(k.Document) {
		return errNotHere
	}
	for _, files := range []map[string]string{k.Files, k.Folders} {
		for rel, sum := range files {
			if !validSnapshotPath(rel) {
				return fmt.Errorf("a file outside the app: %s", rel)
			}
			if !has(sum) {
				return errNotHere
			}
		}
	}
	return nil
}

// Only a backup of this installation may replace its data. A separate
// review binds confirmation to the index and thus every content hash.
func (st *storage) restore(id string, req restoreRequest, review bool) (restored, error) {
	var result restored
	name := req.Name
	folder := metaOf(st.s.data, id).Storage
	if folder == "" || !keptName.MatchString(name) {
		return result, errors.New("no such time it was kept")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	p, err := st.destination(folder, id)
	if err != nil {
		return result, err
	}
	defer func() { _ = p.close() }()
	k, err := readKept(p, name)
	if err != nil {
		return result, errors.New("no such time it was kept")
	}
	if err := k.validate(p, id); err != nil {
		return result, err
	}
	foreign := !k.belongs(st.owner, st.lineage(id))
	if foreign != (review || req.Copy != "") {
		return result, errChanged
	}
	if foreign {
		b, err := json.Marshal(k)
		if err != nil {
			return result, err
		}
		sum := sha256.Sum256(b)
		result.digest = hex.EncodeToString(sum[:])
		if !review && req.Copy != result.digest {
			return result, errChanged
		}
	}
	work, err := os.MkdirTemp(st.s.data, ".restore-")
	if err != nil {
		return result, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	files, folders, document := filepath.Join(work, "app"), filepath.Join(work, "folders"), ""
	budget := maxBackupBytes
	selected := k.Files
	if review {
		if k.Files["app.json"] == "" {
			return result, errNotHere
		}
		selected = map[string]string{"app.json": k.Files["app.json"]}
		budget = maxBackupIndex
	}
	if err := unpack(p, selected, files, &budget); err != nil {
		return result, err
	}
	app, err := readApp(files)
	if err != nil || app.ID != id {
		return result, errors.New("the saved app has the wrong identity")
	}
	if app.Editable != nil && !*app.Editable {
		return result, errMakerLocked
	}
	if review {
		result.app = app
		result.reaches = reaches(app)
		return result, nil
	}
	if err := entryPage(files); err != nil {
		return result, err
	}
	if err := unpack(p, k.Folders, folders, &budget); err != nil {
		return result, err
	}
	if k.Document != "" {
		budget = min(budget, int64(maxState))
		if err := unpack(p, map[string]string{"doc": k.Document}, filepath.Join(work, "state"), &budget); err != nil {
			return result, err
		}
		document = filepath.Join(work, "state", "doc")
		b, err := os.ReadFile(document) //nolint:gosec // fixed file inside this private restore staging directory
		if err != nil || !json.Valid(b) {
			return result, errors.New("the saved document is incomplete")
		}
	}
	for _, dir := range []string{"state", "folders", "revisions"} {
		if err := os.MkdirAll(filepath.Join(st.s.data, dir), 0700); err != nil {
			return result, err
		}
	}
	return st.publishBackup(app, k, folder, foreign, []string{files, folders, document})
}

// All selected files have been staged before retention can prune anything.
// An independent copy receives a new id, local tool names and fresh history.
func (st *storage) publishBackup(app AppInfo, k keptApp, folder string, foreign bool, files []string) (restored, error) {
	s := st.s
	var result restored
	if !foreign {
		if !approvedReach(app, metaOf(s.data, app.ID)) {
			return result, errNewReach
		}
		if err := s.validateAppGraph(app); err != nil {
			return result, err
		}
		doc := s.state(app.ID)
		doc.mu.Lock()
		defer doc.mu.Unlock()
		if err := st.keepIn(app.ID, folder); err != nil {
			return result, err
		}
	}
	revMu.Lock()
	defer revMu.Unlock()
	if metaOf(s.data, app.ID).Locked {
		return result, errLocked
	}
	if foreign {
		id, err := freeID(s.data, app.ID+"-copy")
		if err != nil {
			return result, err
		}
		if err := rewriteManifest(files[0], id, app.Name+" (copy)"); err != nil {
			return result, err
		}
		app, err = readApp(files[0])
		if err != nil {
			return result, err
		}
		if err := s.validateAppGraph(app); err != nil {
			return result, err
		}
		files = append(files, "")
	} else if _, err := commitLocked(s.data, app.ID, "Before going back"); err != nil {
		return result, err
	}
	result.app = app
	err := publishApp(s.data, app, s, files, func() error {
		var err error
		result.revision, err = commitLocked(s.data, app.ID, "From the folder: "+k.At.Format(time.RFC3339))
		if err == nil && foreign {
			return recordLocalApp(s.data, app.ID, "")
		}
		return err
	}, nil)
	s.published(app.ID, result.revision, err)
	return result, err
}

// unpack only receives validated paths. The caller owns the private staging
// directory and removes it on all exits.
func unpack(p *folderPlace, files map[string]string, to string, budget *int64) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for rel, sum := range files {
		dest := filepath.Join(to, filepath.FromSlash(rel))
		if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
			return fs.ErrExist
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // an app's folders hold its page, served as web files
			return err
		}
		r, err := treeFile(p.root, blob(sum))
		if err == nil {
			h := sha256.New()
			limited := &io.LimitedReader{R: r, N: *budget + 1}
			err = writeFile(dest, io.TeeReader(limited, h))
			*budget = limited.N - 1
			if err == nil && (*budget < 0 || hex.EncodeToString(h.Sum(nil)) != sum) {
				err = errors.New("damaged or oversized backup file")
			}
			_ = r.Close()
		}
		if err != nil {
			return err
		}
	}
	return nil
}
