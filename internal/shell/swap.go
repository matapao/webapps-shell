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
// The journal contains only booleans. All paths are derived locally, never
// taken from the backup. Removal of the journal commits the transaction.
func targets(data, id string) []string {
	return []string{appDir(data, id), filepath.Join(data, "folders", id), filepath.Join(data, "state", id+".json")}
}
func journal(data, id string) string { return filepath.Join(data, "transactions", id+".json") }
func existsForSwap(p string) (bool, error) {
	_, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func replaceAll(data, id string, src []string, finish func() error) error {
	if !appID.MatchString(id) || len(src) != 1 && len(src) != 3 {
		return fs.ErrInvalid
	}
	if err := recoverUpdate(data, id); err != nil {
		return err
	}
	dest := targets(data, id)[:len(src)]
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
	b, _ := json.Marshal(had)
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
	if err := os.Remove(file); err != nil {
		return fail(err)
	}
	for _, p := range dest {
		_ = os.RemoveAll(p + ".previous")
	}
	return nil
}

func recoverUpdate(data, id string) error {
	file := journal(data, id)
	b, err := os.ReadFile(file) //nolint:gosec // fixed journal directory and validated app id
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var had []bool
	if json.Unmarshal(b, &had) != nil || len(had) != 1 && len(had) != 3 {
		return fmt.Errorf("invalid recovery record for %s", id)
	}
	for i, p := range targets(data, id)[:len(had)] {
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
	return os.Remove(file)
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
