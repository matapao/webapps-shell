package shell

// Rooms: an app's pages' live messaging (internal/rooms), one socket a page
// at /.webapps/rooms on its app's origin, as a page here, on a device or on
// a public name opens it. The same rooms whichever way: a page here and one
// on another device meet in them.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"

	"rsc.io/qr"
)

const (
	roomsPath   = "/.webapps/rooms"    // a page's socket
	roomsModule = "/.webapps/rooms.js" // its client, which the page imports
	// The same client as a classic script, for browsers too old to import
	// rooms.js (iOS 9 and 10, Chrome before 61): a phone kept as a controller.
	roomsLegacy = "/.webapps/rooms.legacy.js"
)

// pageOriginKey is the origin a page that reached the shell through the
// gateway has: its links are of it.
type pageOriginKey struct{}

// Only the authenticated browser channel sets this value. Neither an
// Origin header nor a device cookie can select the stream transport.
type roomDeviceKey struct{}

func withRoomDevice(ctx context.Context, device []byte) context.Context {
	return context.WithValue(ctx, roomDeviceKey{}, sha256.Sum256(device))
}

// roomsSocket takes the app from its current host, never from a join event.
func (s *shell) roomsSocket(w http.ResponseWriter, r *http.Request) {
	app, _ := s.origin(r)
	if app == "" {
		http.NotFound(w, r)
		return
	}
	if !originMatchesOrAbsent(r, "http://"+r.Host) {
		http.Error(w, "the app's own page alone", http.StatusForbidden)
		return
	}
	if _, ok := s.verifiedApp(app); !ok {
		refuseChanged(w, r)
		return
	}
	var page string
	if r.Header.Get("Origin") != "" {
		page, _ = r.Context().Value(pageOriginKey{}).(string)
		if page == "" {
			page = "http://" + strings.ToLower(r.Host)
		}
	}
	current := func() bool {
		// A reset publishes the new host before retiring the previous rooms.
		// Never wait while holding the rooms lock or keep a lease for the socket.
		lease := s.appAccess(app)
		if !lease.TryRLock() {
			return false
		}
		defer lease.RUnlock()
		a, ok := s.hostApp(r.Host)
		return ok && a == app
	}
	if key, ok := r.Context().Value(roomDeviceKey{}).([32]byte); ok {
		d, _ := r.Context().Value(deviceKey{}).(*Device)
		if d == nil || d.Direct || !d.Approved || d.GuestView != "" || !s.deviceCurrent(r, app) {
			http.NotFound(w, r)
			return
		}
		binding := fmt.Sprintf("%s:%d:%x", d.ID, d.Revision, key)
		s.rooms.ServeStream(w, r, app, page, binding, current)
		return
	}
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	s.rooms.ServeCurrent(w, r, app, page, current)
}

// qrImage is a QR code of text, as a PNG data URL.
func qrImage(text string) (string, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	c.Scale = 8
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.PNG()), nil
}

// pageModule serves a client the shell's page has for any app's page.
func pageModule(file string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := pageFiles.ReadFile("page/js/" + file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Content-Type-Options", "nosniff")
		// The response is a fixed, embedded script. The request supplies no bytes.
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
		_, _ = w.Write(b)
	}
}
