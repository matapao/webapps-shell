package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// An update can replace the app alone or the app, document and folders.
// Only locally derived paths are used in recovery. The journal also covers
// the mutable Git index and references, verification record and app settings.
// Git objects are immutable. An interrupted commit may leave unreachable
// objects, but it must not move the active revision.
type checkpoint struct {
	Had     []bool
	Meta    appMeta
	Seal    []byte
	History bool
}

func transactionPaths(data, id string) []string {
	return append(targets(data, id), revDir(data, id))
}

func saveCheckpoint(data, id string, had []bool) (checkpoint, error) {
	settings, err := readMetaChecked(data)
	if err != nil {
		return checkpoint{}, err
	}
	cp := checkpoint{Had: had, Meta: settings[id]}
	cp.Seal, err = os.ReadFile(sealFile(data, id))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cp, err
	}
	if len(had) == 4 {
		return cp, nil
	} // the complete old repository moves aside
	repo := revDir(data, id)
	cp.History, err = existsForSwap(repo)
	if err != nil || !cp.History {
		return cp, err
	}
	dir := journal(data, id) + ".git-state"
	if err := os.RemoveAll(dir); err != nil {
		return cp, err
	}
	return cp, copyReferences(repo, dir)
}

func copyReferences(src, dst string) error {
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	for _, name := range []string{"HEAD", "index", "packed-refs", "refs"} {
		from, to := filepath.Join(src, name), filepath.Join(dst, name)
		if err := os.RemoveAll(to); err != nil {
			return err
		}
		exists, err := existsForSwap(from)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if name == "refs" {
			if err := copyTree(from, to); err != nil {
				return err
			}
			continue
		}
		b, err := os.ReadFile(from) //nolint:gosec // fixed Git filenames in the profile's private revision store
		if err != nil {
			return err
		}
		if err := writeAtomic(to, b); err != nil {
			return err
		}
	}
	return nil
}

func (cp checkpoint) restore(data, id string) error {
	if len(cp.Had) != 4 {
		repo := revDir(data, id)
		if cp.History {
			dir := journal(data, id) + ".git-state"
			if _, err := os.Stat(dir); err != nil {
				return err
			}
			if err := copyReferences(dir, repo); err != nil {
				return err
			}
		} else if err := os.RemoveAll(repo); err != nil {
			return err
		}
	}
	if cp.Seal == nil {
		if err := unseal(data, id); err != nil {
			return err
		}
	} else if err := writeAtomic(sealFile(data, id), cp.Seal); err != nil {
		return err
	}
	return setMeta(data, id, func(m *appMeta) { *m = cp.Meta })
}

func targets(data, id string) []string {
	return []string{appDir(data, id), filepath.Join(data, "folders", id), filepath.Join(data, "state", id+".json")}
}
func journal(data, id string) string { return filepath.Join(data, "transactions", id+".json") }

// The transaction renames entries inside the profile. A redirected parent
// directory must not put someone else's files in the path of a deletion.
func checkDeletePaths(data, id string) error {
	for _, file := range append(transactionPaths(data, id), journal(data, id), sealFile(data, id)) {
		info, err := os.Lstat(filepath.Dir(file))
		if !errors.Is(err, fs.ErrNotExist) && (err != nil || !info.IsDir()) {
			return fs.ErrPermission
		}
	}
	return nil
}

var errDeleteCleanup = errors.New("deleted app awaits file cleanup")

// A committed deletion can only move forward. Keep the journal until all
// copies are gone, then retain only the fact that this id was previously used.
func finishDeletion(data, id string) error {
	if err := checkDeletePaths(data, id); err != nil {
		return err
	}
	file := journal(data, id)
	for _, p := range transactionPaths(data, id) {
		if err := os.RemoveAll(p + ".previous"); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(file + ".git-state"); err != nil {
		return err
	}
	return os.Rename(file, file+".deleted")
}

func existsForSwap(p string) (bool, error) {
	_, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func replaceAll(data, id string, src []string, finish func() error) error {
	if !appID.MatchString(id) || len(src) != 1 && len(src) != 3 && len(src) != 4 {
		return fs.ErrInvalid
	}
	if err := recoverUpdate(data, id); err != nil {
		return err
	}
	dest := transactionPaths(data, id)[:len(src)]
	had := make([]bool, len(src))
	for i, p := range dest {
		ok, err := existsForSwap(p)
		if err != nil {
			return err
		}
		had[i] = ok
		if err := os.RemoveAll(p + ".previous"); err != nil {
			return err
		}
	}
	file := journal(data, id)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	cp, err := saveCheckpoint(data, id, had)
	if err != nil {
		return err
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	if err := writeAtomic(file, b); err != nil {
		return err
	}
	fail := func(err error) error { return errors.Join(err, recoverUpdate(data, id)) }
	for i, source := range src {
		p := dest[i]
		if had[i] {
			if err := os.Rename(p, p+".previous"); err != nil {
				return fail(err)
			}
		}
		if source != "" {
			if err := os.Rename(source, p); err != nil {
				return fail(err)
			}
		}
	}
	if err := finish(); err != nil {
		return fail(err)
	}
	if len(src) == 4 && src[0] == "" {
		if err := writeAtomic(file, []byte("deleted")); err != nil {
			return fail(err)
		}
		if err := finishDeletion(data, id); err != nil {
			return errors.Join(errDeleteCleanup, err)
		}
		return nil
	}
	if err := os.Remove(file); err != nil {
		return fail(err)
	}
	_ = os.RemoveAll(file + ".git-state")
	for _, p := range dest {
		_ = os.RemoveAll(p + ".previous")
	}
	return nil
}

func recoverUpdate(data, id string) error {
	file := journal(data, id)
	b, err := os.ReadFile(file) //nolint:gosec // fixed journal directory and validated app id
	if errors.Is(err, fs.ErrNotExist) {
		// Even losing apps.json between a deletion and a fresh install must
		// never revive the original browser origin or its credentials.
		if deleted, err := existsForSwap(file + ".deleted"); err != nil {
			return err
		} else if deleted && metaOf(data, id) == (appMeta{}) {
			return setMeta(data, id, func(m *appMeta) { m.Installation = randID() })
		}
		return nil
	}
	if err != nil {
		return err
	}
	if string(b) == "deleted" {
		return finishDeletion(data, id)
	}
	var cp checkpoint
	legacy := len(b) > 0 && b[0] == '['
	if legacy {
		err = json.Unmarshal(b, &cp.Had)
	} else {
		err = json.Unmarshal(b, &cp)
	}
	had := cp.Had
	if err != nil || len(had) != 1 && len(had) != 3 && (legacy || len(had) != 4) {
		return fmt.Errorf("invalid recovery record for %s", id)
	}
	for i, p := range transactionPaths(data, id)[:len(had)] {
		previous := p + ".previous"
		ok, err := existsForSwap(previous)
		if err != nil {
			return err
		}
		if !ok && had[i] {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
		if ok {
			if err := os.Rename(previous, p); err != nil {
				return err
			}
		}
	}
	if !legacy {
		if err := cp.restore(data, id); err != nil {
			return err
		}
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	_ = os.RemoveAll(file + ".git-state")
	return nil
}

func recoverUpdates(data string) error {
	entries, err := os.ReadDir(filepath.Join(data, "transactions"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && appID.MatchString(id) {
			if err := recoverUpdate(data, id); err != nil {
				return err
			}
		}
	}
	return nil
}
