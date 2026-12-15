// Package shell provides the desktop and browser interface to an indre host.
package shell

import (
	"context"
	"embed"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/matapao/indre"
)

//go:embed all:page
var pageFiles embed.FS

// Serve runs the host and its browser interface in one process.
func Serve(ctx context.Context, o indre.Options) error {
	bundles, err := bundledApps()
	if err != nil {
		return err
	}
	page, err := fs.Sub(pageFiles, "page")
	if err != nil {
		return err
	}
	o.Bundles = bundles
	o.ApplyName = desktopNamer()
	o.Frontend = indre.Frontend{
		Home:    http.FileServerFS(page),
		Rooms:   http.HandlerFunc(roomsClient),
		Device:  devicePage,
		Changed: refuseChanged,
		SignIn:  signInPage,
		NewPage: newPage,
	}
	ready := o.Ready
	o.Ready = func(addr string) {
		slog.Info("Use webapps-shell open to open this profile")
		if ready != nil {
			ready(addr)
		}
	}
	return indre.Serve(ctx, o)
}

// Only this embedded module is shared with application origins.
func roomsClient(w http.ResponseWriter, r *http.Request) {
	b, err := pageFiles.ReadFile("page/js/rooms.js")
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
