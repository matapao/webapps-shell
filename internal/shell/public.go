package shell

// Public names: the home and the apps this shell serves to anyone through the
// gateway, as a web server does. A visitor gets the home's page and its apps'
// icons, a public app's own files, and the public apps as packages to install
// in another WebApps, with their catalogue (catalogue.go): never the person's
// API, an app's API, a device's pairing, or anything kept.

import (
	"context"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
)

// publicApp is an app on the public home: its icon and where it opens.
type publicApp struct {
	app         AppInfo
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	URL         string `json:"url"`
}

// publicApps are the public apps installed, by name.
func (rm *remote) publicApps() []publicApp {
	out := []publicApp{}
	conf, _ := rm.confNow()
	for name, id := range conf.Public {
		a, ok := rm.s.verifiedApp(id)
		if !ok {
			continue
		}
		p := publicApp{app: a, ID: a.ID, Name: a.Name, Version: a.Version, Description: a.Description,
			URL: "https://" + name + "/apps/" + a.ID + "/"}
		if a.Icon != "" {
			p.Icon = "https://" + name + a.Icon
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// homeFiles are the home page's own files: the page and what it loads.
func homeFile(p string) bool {
	return p == "/" || p == "/shell/shell.css" || p == "/shell/icon.svg" ||
		(strings.HasPrefix(p, "/shell/js/") && strings.HasSuffix(p, ".js"))
}

// public serves a public name: the home (home), or app's files and its
// rooms' socket, which its page alone opens.
func (rm *remote) public(w http.ResponseWriter, r *http.Request, next http.Handler, name, app string, home bool) {
	h := w.Header()
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "only files here", http.StatusMethodNotAllowed)
		return
	}
	p := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") && p != "/" {
		p += "/"
	}
	local, page := "", ""
	switch {
	case !home && p == roomsPath:
		page = "https://" + name
		if r.Header.Get("Origin") != page {
			http.Error(w, "the app's own page alone", http.StatusForbidden)
			return
		}
		local = strings.TrimPrefix(rm.s.appOrigin(app), "http://")
	case home && p == "/shell/public":
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("Cache-Control", "no-cache")
		writeJSON(w, 200, map[string]any{"name": rm.s.namer.Name(), "apps": rm.publicApps()})
		return
	case p == wellKnown:
		// The apps it offers to install, as a catalogue any WebApps reads (catalogue.go), and any page may.
		h.Set("Cache-Control", "no-cache")
		h.Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodHead {
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, 200, rm.catalogue(name, app, home))
		return
	case strings.HasPrefix(p, packagesAt) && strings.HasSuffix(p, ".webapp"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, packagesAt), ".webapp")
		a, ok := rm.s.verifiedApp(id)
		if !ok || !rm.offered(id, app, home) {
			http.NotFound(w, r)
			return
		}
		h.Set("Access-Control-Allow-Origin", "*")
		rm.s.servePackage(w, r, a)
		return
	case home && homeFile(p):
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		local = rm.s.addr
	case !home && p == "/":
		http.Redirect(w, r, "/apps/"+app+"/", http.StatusFound)
		return
	case !home && (p == "/apps/"+app || strings.HasPrefix(p, "/apps/"+app+"/") || p == roomsModule):
		// Opened from the home, in its frame, or on its own.
		fa := "'self'"
		if conf, _ := rm.confNow(); conf.Home != "" {
			fa += " https://" + conf.Home
		}
		h.Set("Content-Security-Policy", "frame-ancestors "+fa)
		local = strings.TrimPrefix(rm.s.appOrigin(app), "http://")
	default:
		http.NotFound(w, r)
		return
	}
	// As the page or the app's files are served here, with nothing of the
	// visitor's passed on: no cookie, no token.
	q := r.Clone(context.WithValue(r.Context(), pageOriginKey{}, page))
	q.Host, q.RemoteAddr, q.TLS = local, "127.0.0.1:0", nil
	q.URL.Path = p
	q.Header.Del("Cookie")
	q.Header.Del("Authorization")
	q.Header.Del("Origin")
	if page != "" { // as the app's page here opens it
		q.Header.Set("Origin", "http://"+local)
	}
	next.ServeHTTP(w, q)
}

// offered says whether a public name offers the app id: the home its public
// apps, an app's name that app.
func (rm *remote) offered(id, app string, home bool) bool {
	if !home {
		return id == app
	}
	conf, _ := rm.confNow()
	for _, a := range conf.Public {
		if a == id {
			return true
		}
	}
	return false
}

// catalogue is what a public name offers to install: the home its public
// apps, an app's name that app, each package at the name asked.
func (rm *remote) catalogue(name, app string, home bool) catalogue {
	c := catalogue{Name: rm.s.namer.Name(), Apps: []listing{}}
	for _, p := range rm.publicApps() {
		if !rm.offered(p.ID, app, home) {
			continue
		}
		var sum string
		err := rm.s.exportPackage(p.app, func(_ io.ReadSeeker, hash string) { sum = hash })
		if err != nil {
			continue
		}
		c.Apps = append(c.Apps, listing{ID: p.ID, Name: p.Name, Version: p.Version, Description: p.Description, Icon: p.Icon,
			Package: "https://" + name + packagesAt + p.ID + ".webapp", SHA256: sum})
	}
	return c
}
