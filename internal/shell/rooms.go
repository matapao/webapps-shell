package shell

// Rooms: an app's pages' live messaging (internal/rooms), one socket a page
// at /.webapps/rooms on its app's origin, as a page here, on a device or on
// a public name opens it. The same rooms whichever way: a page here and one
// on another device meet in them.

import (
	"encoding/base64"
	"net/http"
	"strings"

	"rsc.io/qr"
)

const (
	roomsPath   = "/.webapps/rooms"    // a page's socket
	roomsModule = "/.webapps/rooms.js" // its client, which the page imports
)

// pageOriginKey is the origin a page that reached the shell through the
// gateway has: its links are of it.
type pageOriginKey struct{}

// roomsSocket takes an app's page's socket: from its own origin alone.
func (s *shell) roomsSocket(w http.ResponseWriter, r *http.Request) {
	app, _ := s.origin(r)
	if app == "" {
		http.NotFound(w, r)
		return
	}
	if !strings.EqualFold(r.Header.Get("Origin"), "http://"+r.Host) {
		http.Error(w, "the app's own page alone", http.StatusForbidden)
		return
	}
	page, _ := r.Context().Value(pageOriginKey{}).(string)
	if page == "" {
		page = "http://" + strings.ToLower(r.Host)
	}
	s.rooms.Serve(w, r, app, page)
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
