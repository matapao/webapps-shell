package shell

// A device's seat: at its home, the shell's own page, as this computer has
// it, with what a device may do there and nothing more. It opens the apps it
// reaches, alone or side by side, and the views it saved of them, its own
// alone. A guest has just one read-only WebView and no app access.
// One the person lets change apps (Device.Edit) also takes those apps
// back to a version, locks them and copies them. A device never starts a turn:
// no assistant, no maker, no agent of this computer's at all. The devices, the
// settings and the computer's name are this computer's alone. The page leaves out what a device can't do,
// and the server refuses it all the same.

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"path"
	"slices"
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
	guest := d.GuestView != ""
	if guest {
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if !wy.secure() || !originMatchesOrAbsent(r, wy.origin) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if r.URL.EscapedPath() != p || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
	}
	switch {
	case get && homeFile(p):
		rm.asPerson(w, r, false)
		return
	case get && p == "/shell/seat":
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		info := map[string]any{"seat": "device", "label": d.Label, "edit": d.Edit, "token": rm.homeToken(d)}
		if guest {
			info["guestView"], info["edit"] = d.GuestView, false
		}
		writeJSON(w, 200, info)
		return
	case guest && p != "/shell/webviews":
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+rm.homeToken(d))) != 1 {
		http.Error(w, "only the page here asks this", http.StatusUnauthorized)
		return
	}
	if !guest && !originMatchesOrAbsent(r, wy.origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if guest {
		// Always read the immutable ID again. A deleted WebView cannot
		// be recovered by keeping a home tab or its token open.
		v, err := rm.s.webViewByID(d.GuestView)
		if err != nil || !rm.attach(r, d, deviceHome) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"views": []webView{v}})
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
	ID           string `json:"id"`
	Installation string `json:"installation"`
	Build        string `json:"build"`
	Name         string `json:"name"`
	Version      string `json:"version,omitempty"`
	Icon         string `json:"icon,omitempty"`
	URL          string `json:"url"`
	Locked       bool   `json:"locked,omitempty"`
	Maker        bool   `json:"maker,omitempty"`
	CopyOf       string `json:"copyOf,omitempty"`
}

// seatApps answers the apps d reaches; with what the shell keeps of each
// (locks, copies) when it may change them.
func (rm *remote) seatApps(w http.ResponseWriter, d *Device, wy way) {
	revMu.RLock()
	rm.mu.Lock()
	current := rm.devices[d.ID]
	valid := current != nil && current.Revision == d.Revision
	rm.mu.Unlock()
	if !valid {
		revMu.RUnlock()
		http.Error(w, "the device changed", http.StatusForbidden)
		return
	}
	meta := rm.s.metaSnapshot()
	apps := []seatApp{}
	for _, a := range rm.s.Apps() {
		if !d.reaches(a.ID) {
			continue
		}
		m := checkedMeta(rm.s.data, a.ID, meta)
		if !rm.s.validApp(a, m) {
			continue
		}
		sa := seatApp{ID: a.ID, Name: a.Name, Version: a.Version, URL: wy.origin + openPath + a.ID,
			Installation: m.Installation, Build: rm.s.appAccess(a.ID).build}
		if d.Edit {
			sa.Locked, sa.Maker = m.Locked, m.Maker
		}
		if from := m.CopyOf; d.Edit && d.reaches(from) {
			sa.CopyOf = from
		}
		if a.Icon != "" {
			sa.Icon = wy.origin + iconPath + a.ID
		}
		apps = append(apps, sa)
	}
	revMu.RUnlock()
	writeJSON(w, 200, map[string]any{"apps": apps, "edit": d.Edit})
}

// seatEdit serves a device that may change apps: the versions of the apps it
// reaches, their lock, and copies of them, asked of the shell as the person
// asks them. Never a turn.
func (rm *remote) seatEdit(w http.ResponseWriter, r *http.Request, d *Device, p string) {
	app, rest := "", ""
	if after, ok := strings.CutPrefix(p, "/shell/apps/"); ok {
		app, rest, _ = strings.Cut(after, "/")
	}
	if !appID.MatchString(app) || !d.reaches(app) {
		http.NotFound(w, r)
		return
	}
	// The forwarded route runs with the owner's token. Check before dispatch
	// and again in checkEditor while replacement is excluded.
	if !d.Edit || !rm.attach(r, d, app) {
		http.NotFound(w, r)
		return
	}
	switch m := r.Method; {
	case m == http.MethodGet && (rest == "revisions" || strings.HasPrefix(rest, "revisions/")),
		m == http.MethodPost && (rest == "restore" || rest == "copy"),
		m == http.MethodPut && rest == "lock":
		rm.asPerson(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, d)), true)
	default:
		http.NotFound(w, r)
	}
}

var errCopyGrant = errors.New("could not save the device's access to the copy")

// Keep the grant and the copied app in the same publication. If saving the
// grant fails, publishApp restores the files, metadata, history and graph.
func (s *shell) publishCopy(src string, app AppInfo, files []string, d *Device) error {
	data := s.data
	finish := func() error { return recordLocalApp(data, app.ID, src) }
	if d == nil {
		return publishApp(data, app, s, files, finish, nil)
	}
	rm := s.remote
	if rm == nil {
		return errCopyGrant
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	kept := rm.devices[d.ID]
	if kept == nil || gone(kept) || !kept.Approved || kept.Revision != d.Revision || !kept.Edit || !kept.reaches(src) {
		return errChanged
	}
	before := *kept
	err := publishApp(data, app, s, files, finish, func() error {
		if kept.reaches(app.ID) {
			return nil
		}
		kept.Apps = append(slices.Clone(kept.Apps), app.ID)
		kept.Revision++
		if err := rm.saveLocked(); err != nil {
			return errCopyGrant
		}
		return nil
	})
	if err != nil && kept.Revision != before.Revision {
		*kept = before
		if rm.saveLocked() != nil {
			rm.revokedLocked()
		}
	}
	return err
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
	// Forward exactly the path authorized above, without alternate
	// escaped segments that the receiving mux could route differently.
	q.URL.Path, q.URL.RawPath = path.Clean("/"+r.URL.Path), ""
	if api {
		q.Header.Set("Authorization", "Bearer "+rm.s.token)
	}
	rm.next.ServeHTTP(noStore{w}, q)
}
