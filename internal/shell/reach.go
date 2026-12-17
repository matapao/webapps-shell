package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

var errNewReach = errors.New("what the app reaches has changed, review it and install it again in WebApps")

const offlineReach = "offline"

func hasReach(app AppInfo) bool {
	return app.Graph != nil || app.LocalTools || len(app.HTTPS) != 0
}

// Only a reviewed publication can change the network settings of an
// installation. The live app directory is writable by its maker.
func reachDigest(app AppInfo, installation string) (string, error) {
	if !hasReach(app) {
		return offlineReach, nil
	}
	// A client's endpoint and kind-specific configuration are not part of
	// its exported JSON. Include those too, without storing their contents.
	clients := map[string]string{}
	if app.Graph != nil {
		for name, c := range app.Graph.Clients {
			clients[name] = c.ConfigDigest()
		}
	}
	b, err := json.Marshal([]any{app.ID, installation, app.HTTPS, app.LocalTools, app.Graph, clients})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func approvedReach(app AppInfo, m appMeta) bool {
	if m.Reach == "" {
		return !hasReach(app)
	}
	digest, err := reachDigest(app, m.Installation)
	return err == nil && digest == m.Reach
}

// Called under the publication lock with the checked candidate, never a
// fresh read of a live app. The update journal includes this metadata.
func approveReach(data string, app AppInfo) error {
	m := metaOf(data, app.ID)
	if m.Installation == "unavailable" {
		return errNewReach
	}
	digest, err := reachDigest(app, m.Installation)
	if err != nil || digest == m.Reach {
		return err
	}
	return setMeta(data, app.ID, func(m *appMeta) { m.Reach = digest })
}

// Bootstrap existing installations once, before agents or connections run.
// A later revision of a raw maker edit is never evidence of approval.
func (s *shell) initReach() error {
	marker := filepath.Join(s.data, "reach-v1")
	if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	all, err := readMetaChecked(s.data)
	if err != nil {
		return err
	}
	// Mark even offline and unverified entries. Losing the marker must
	// not turn later maker edits into a legacy install. Without a prior
	// installation record there is nothing to migrate.
	for id, m := range all {
		if !appID.MatchString(id) || m.Kind == "" || m.Reach != "" {
			continue
		}
		app, ok := s.installed(id)
		if !ok || s.filesChanged(id, checkedMeta(s.data, id, all)) || hasReach(app) && !recordedManifest(s.data, app) {
			if err := setMeta(s.data, id, func(m *appMeta) { m.Reach = "unverified" }); err != nil {
				return err
			}
		} else if err := approveReach(s.data, app); err != nil {
			return err
		}
	}
	return writeAtomic(marker, []byte("1\n"))
}

func recordedManifest(data string, app AppInfo) bool {
	if _, err := readStored(filepath.Join(revDir(data, app.ID), "HEAD"), 1024); err != nil {
		return false
	}
	repo, err := repoOf(data, app.ID)
	if err != nil {
		return false
	}
	ref, err := repo.Head()
	if err != nil {
		return false
	}
	c, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return false
	}
	f, err := c.File("app.json")
	if err != nil {
		return false
	}
	r, err := f.Reader()
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	sum := sha256.New()
	_, err = io.Copy(sum, r)
	return err == nil && [32]byte(sum.Sum(nil)) == app.manifestSum
}
