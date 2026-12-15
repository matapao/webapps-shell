package shell

// Public names: the home and the apps this shell serves to anyone through the
// gateway, as a web server does. Each public name gets its own files and
// rooms. The person's API, an app's API, installation packages and device
// pairing stay private.

import (
	"context"
	"net"
	"net/http"
	"path"
	"sort"
	"strings"
)

// publicApp is an app on the public home: its icon and where it opens.
type publicApp struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	URL         string `json:"url"`
}

// publicApps are the public apps installed, by name.
func (rm *remote) publicApps() []publicApp {
	revMu.RLock()
	defer revMu.RUnlock()
	out := []publicApp{}
	conf, _ := rm.confNow()
	for name, id := range conf.Public {
		a, ok := rm.s.verifiedApp(id)
		if !ok || metaOf(rm.s.data, id).Installation != conf.Installations[id] {
			continue
		}
		p := publicApp{ID: a.ID, Name: a.Name, Version: a.Version, Description: a.Description,
			URL: "https://" + name + "/apps/" + a.ID + "/"}
		if a.Icon != "" {
			p.Icon = "https://" + name + a.Icon
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// homeFile admits only the home page, its modules and its installable assets.
func homeFile(p string) bool {
	switch p {
	case "/", "/shell/shell.css", "/shell/icon.svg", "/shell/manifest.json", "/shell/apple-touch-icon.png",
		"/shell/icon-192.png", "/shell/icon-512.png", "/shell/icon-maskable-512.png":
		return true
	}
	return strings.HasPrefix(p, "/shell/js/") && strings.HasSuffix(p, ".js")
}

// Forward the same path that was checked, preserving directory links.
func pagePath(r *http.Request) string {
	p := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") && p != "/" {
		p += "/"
	}
	return p
}

func appPageFile(app, p string) bool {
	return p == "/apps/"+app || strings.HasPrefix(p, "/apps/"+app+"/") || p == roomsModule || p == roomsLegacy
}

// public serves the public home or an app on its own public name.
func (rm *remote) public(w http.ResponseWriter, r *http.Request, next http.Handler, name, app string, home bool) {
	h := w.Header()
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "only files here", http.StatusMethodNotAllowed)
		return
	}
	p := pagePath(r)
	local, page := "", ""
	if !home {
		// publicFor may have matched a previous installation. Capture the
		// exact local host while the public name still belongs to this app.
		lease := rm.s.appAccess(app)
		lease.RLock()
		conf, _ := rm.confNow()
		current := conf.Public[name] == app && metaOf(rm.s.data, app).Installation == conf.Installations[app]
		local = strings.TrimPrefix(rm.s.appOrigin(app), "http://")
		lease.RUnlock()
		if !current {
			http.NotFound(w, r)
			return
		}
	}
	switch {
	case !home && p == roomsPath, home && r.Method == http.MethodGet && p == "/shell/steer":
		page = "https://" + name
		// Only app rooms accept a client without an Origin, for invite-only joins.
		if !originMatchesOrAbsent(r, page) || home && r.Header.Get("Origin") != page {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		// After the upgrade HTTP will no longer close this connection.
		// Register before dispatch, and refuse upgrades during shutdown.
		if c, ok := r.Context().Value(connKey{}).(net.Conn); ok {
			rm.mu.Lock()
			if rm.off || rm.publicRooms == nil {
				rm.mu.Unlock()
				http.Error(w, "relay is off", http.StatusServiceUnavailable)
				return
			}
			rm.publicRooms[c] = true
			rm.mu.Unlock()
			defer func() {
				rm.mu.Lock()
				delete(rm.publicRooms, c)
				rm.mu.Unlock()
			}()
		} else if home {
			http.Error(w, "missing relay connection", http.StatusServiceUnavailable)
			return
		}
		if home {
			// A colon can never occur in an app ID. Each public home has a
			// separate set of rooms even if the configured name changes.
			rm.s.rooms.ServeCurrent(w, r, "home:"+name, page, func() bool {
				conf, joined := rm.confNow()
				return joined && conf.Home == name && r.Context().Err() == nil
			})
			return
		}
	case home && p == "/shell/public":
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("Cache-Control", "no-cache")
		writeJSON(w, 200, map[string]any{"name": rm.s.namer.Name(), "apps": rm.publicApps()})
		return
	case home && homeFile(p):
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		local = rm.s.addr
	case !home && p == "/":
		http.Redirect(w, r, "/apps/"+app+"/", http.StatusFound)
		return
	case !home && appPageFile(app, p):
		// Opened from the home, in its frame, or on its own.
		fa := "'self'"
		if conf, _ := rm.confNow(); conf.Home != "" {
			origin := "https://" + conf.Home
			h.Set("WebApps-Home", origin)
			fa += " " + origin
		}
		h.Set("Content-Security-Policy", "frame-ancestors "+fa)
	default:
		http.NotFound(w, r)
		return
	}
	// As the page or the app's files are served here, with nothing of the
	// visitor's passed on: no cookie, no token.
	q := r.Clone(context.WithValue(r.Context(), pageOriginKey{}, page))
	q.Host, q.RemoteAddr, q.TLS = local, "127.0.0.1:0", nil
	q.URL.Path, q.URL.RawPath = p, ""
	q.Header.Del("Cookie")
	q.Header.Del("Authorization")
	q.Header.Del("Origin")
	if page != "" && r.Header.Get("Origin") != "" { // only a verified page
		q.Header.Set("Origin", "http://"+local)
	}
	next.ServeHTTP(w, q)
}
