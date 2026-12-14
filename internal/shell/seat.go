package shell

// A device's seat: at its home, the shell's own page, as this computer has
// it, with what a device may do there and nothing more. It opens the apps it
// reaches, alone or side by side, and the views it saved of them, its own
// alone. One the person lets change apps (Device.Edit) also takes those apps
// back to a version, locks them and copies them. A device never starts a turn:
// no assistant, no maker, no agent of this computer's at all. The devices, the
// settings and the computer's name are this computer's alone. The page leaves out what a device can't do,
// and the server refuses it all the same.

import (
	"crypto/subtle"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
)

// framerKey is the origin of a device's home, which frames an app's page at
// the app's own address for the device, as this computer's page frames it.
type framerKey struct{}

// homeToken is the token the shell's page on a device asks its home's API
// with: its page alone reads it (its origin's own), so a link from another
// site, which the device's cookie goes with, has none.
func (rm *remote) homeToken(d *Device) string {
	return rm.deviceToken(d.ID, deviceHome, d.Direct)
}

// seat serves the device d at its home, reached one way: the shell's page,
// and what the page asks of the shell as a device may.
func (rm *remote) seat(w http.ResponseWriter, r *http.Request, d *Device, wy way) {
	// Its own page frames the opening of an app here, on the way to the app's
	// own address.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	p := path.Clean("/" + r.URL.Path)
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case get && homeFile(p):
		rm.asPerson(w, r, false)
		return
	case get && p == "/shell/seat":
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		writeJSON(w, 200, map[string]any{"seat": "device", "label": d.Label, "edit": d.Edit, "token": rm.homeToken(d)})
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+rm.homeToken(d))) != 1 {
		http.Error(w, "only the page here asks this", http.StatusUnauthorized)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !strings.EqualFold(o, wy.origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	may := func(view string) bool { return seesView(d, view) }
	switch {
	case r.Method == http.MethodGet && p == "/shell/name":
		writeJSON(w, 200, map[string]any{"name": rm.s.namer.Name(), "named": true})
	case r.Method == http.MethodGet && p == "/shell/apps":
		rm.seatApps(w, d, wy)
	case r.Method == http.MethodGet && p == "/shell/views":
		rm.s.listViews(w, d.ID, may)
	case r.Method == http.MethodPost && p == "/shell/views":
		rm.s.saveView(w, r, d.ID, may)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/shell/views/"):
		rm.s.removeView(w, strings.TrimPrefix(p, "/shell/views/"), d.ID)
	case d.Edit:
		rm.seatEdit(w, r, d, p)
	default:
		http.NotFound(w, r)
	}
}

// seesView says whether d may show and keep a view: one of apps it reaches,
// each one, and an app being made only when it may make them.
func seesView(d *Device, view string) bool {
	apps, making := viewApps(view)
	if len(apps) == 0 || (making && !d.Edit) {
		return false
	}
	for _, a := range apps {
		if !d.reaches(a) {
			return false
		}
	}
	return true
}

// seatApp is an app as a device's page has it: its icon at the device's
// home, and its address there, which opens it (openPath).
type seatApp struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Icon    string `json:"icon,omitempty"`
	URL     string `json:"url"`
	Locked  bool   `json:"locked,omitempty"`
	Maker   bool   `json:"maker,omitempty"`
	CopyOf  string `json:"copyOf,omitempty"`
}

// seatApps answers the apps d reaches; with what the shell keeps of each
// (locks, copies) when it may change them.
func (rm *remote) seatApps(w http.ResponseWriter, d *Device, wy way) {
	meta := map[string]appMeta{}
	if d.Edit {
		metaMu.Lock()
		meta = readMeta(rm.s.data)
		metaMu.Unlock()
	}
	apps := []seatApp{}
	for _, a := range rm.s.Apps() {
		if !d.reaches(a.ID) || !rm.s.activeApp(a.ID) {
			continue
		}
		sa := seatApp{ID: a.ID, Name: a.Name, Version: a.Version, URL: wy.origin + openPath + a.ID, Locked: meta[a.ID].Locked, Maker: meta[a.ID].Maker}
		if from := meta[a.ID].CopyOf; d.reaches(from) {
			sa.CopyOf = from
		}
		if a.Icon != "" {
			sa.Icon = wy.origin + iconPath + a.ID
		}
		apps = append(apps, sa)
	}
	writeJSON(w, 200, map[string]any{"apps": apps})
}

// seatEdit serves a device that may change apps: the versions of the apps it
// reaches, their lock, and copies of them, asked of the shell as the person
// asks them. Never a turn.
func (rm *remote) seatEdit(w http.ResponseWriter, r *http.Request, d *Device, p string) {
	app, rest := "", ""
	if after, ok := strings.CutPrefix(p, "/shell/apps/"); ok {
		app, rest, _ = strings.Cut(after, "/")
	}
	switch m := r.Method; {
	case app != "" && d.reaches(app) && (m == http.MethodGet && (rest == "revisions" || strings.HasPrefix(rest, "revisions/")) ||
		m == http.MethodPost && rest == "restore" || m == http.MethodPut && rest == "lock"):
		rm.asPerson(w, r, true)
	case app != "" && d.reaches(app) && m == http.MethodPost && rest == "copy":
		rm.made(w, r, d, app)
	default:
		http.NotFound(w, r)
	}
}

// made asks the shell for an app copied, as the person asks it; one that d
// doesn't reach yet then joins the apps it reaches.
func (rm *remote) made(w http.ResponseWriter, r *http.Request, d *Device, src string) {
	rec := httptest.NewRecorder()
	rm.asPerson(rec, r, true)
	var got struct {
		ID string `json:"id"`
	}
	if rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &got) == nil && got.ID != "" {
		rm.mu.Lock()
		if kept := rm.devices[d.ID]; kept != nil && kept.Edit && kept.reaches(src) && !kept.reaches(got.ID) {
			kept.Apps = append(kept.Apps, got.ID)
			if err := rm.saveLocked(); err != nil {
				kept.Apps = kept.Apps[:len(kept.Apps)-1]
				rm.mu.Unlock()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			rm.changedLocked()
		}
		rm.mu.Unlock()
	}
	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// asPerson asks the shell what the device's page asked, as this computer's
// page asks it: the page's own files (api false), with nothing of the
// device's passed on; or its API, with the person's token.
func (rm *remote) asPerson(w http.ResponseWriter, r *http.Request, api bool) {
	q := r.Clone(r.Context())
	q.Host, q.RemoteAddr, q.TLS = rm.s.addr, "127.0.0.1:0", nil
	q.Header.Del("Cookie")
	q.Header.Del("Origin")
	q.Header.Del("Authorization")
	if api {
		q.Header.Set("Authorization", "Bearer "+rm.s.token)
	}
	rm.next.ServeHTTP(noStore{w}, q)
}
