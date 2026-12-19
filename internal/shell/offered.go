package shell

// The apps a public home offers other people's WebApps, as any site may (see
// catalogue.go). The home's operator lists them in webapps.json beside
// remote.json, each with its package's SHA-256, and puts the packages in the
// downloads folder as <id>.webapp. Every other app's package stays private.

import (
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
)

// offeredApps is the operator's list, or nil: one entry that isn't as above
// offers none.
func (rm *remote) offeredApps() *catalogue {
	b, err := readStored(filepath.Join(rm.dir, "webapps.json"), 64<<10)
	if err != nil {
		return nil
	}
	var c catalogue
	if err := json.Unmarshal(b, &c); err != nil || len(c.Apps) == 0 || len(c.Apps) > 100 {
		slog.Warn("webapps.json is not a list of 1 to 100 apps", "err", err)
		return nil
	}
	out := &catalogue{Name: c.Name}
	seen := map[string]bool{}
	for _, l := range c.Apps {
		sum, err := hex.DecodeString(l.SHA256)
		if !appID.MatchString(l.ID) || seen[l.ID] || l.Package != "/"+l.ID+".webapp" || err != nil || len(sum) != 32 {
			slog.Warn("webapps.json has an app it can't offer", "app", l.ID)
			return nil
		}
		seen[l.ID] = true
		out.Apps = append(out.Apps, listing{ID: l.ID, Name: l.Name, Version: l.Version, Description: l.Description,
			Icon: l.Icon, Package: l.Package, SHA256: l.SHA256})
	}
	return out
}

func (rm *remote) serveOffered(w http.ResponseWriter, r *http.Request) {
	c := rm.offeredApps()
	if c == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, 200, c)
}

// offeredPackage is a listed app's package in the downloads folder. As for an
// installer, only the original request target is matched.
func (rm *remote) offeredPackage(r *http.Request, name string) (file, media string) {
	if c := rm.offeredApps(); c != nil && r.Host == name {
		for _, l := range c.Apps {
			if r.RequestURI == l.Package {
				return l.ID + ".webapp", "application/octet-stream"
			}
		}
	}
	return "", ""
}
