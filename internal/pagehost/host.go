// Package pagehost builds the two fixed files shared by the public page
// host and shell. It has no device state and no access to the shell.
package pagehost

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/matapao/webapps-shell/internal/channel"
)

//go:embed index.html
var index string

//go:embed worker.js
var script string

var worker = buildWorker()
var workerPath = "/sw-" + WorkerHash() + ".js"

// No dynamic import or evaluation of code fetched via the gateway.
func buildWorker() string {
	page, _ := json.Marshal(index)
	return "const startPage = " + string(page) + ";\n" +
		strings.Replace(channel.ClientJS, "export async function exchange(", "async function exchange(", 1) + "\n" + script
}

func sum(s string, alphabet *base64.Encoding) string {
	d := sha256.Sum256([]byte(s))
	return alphabet.EncodeToString(d[:])
}

// WorkerHash is the SHA-256 digest in the pairing link.
func WorkerHash() string { return sum(worker, base64.RawURLEncoding) }

// WorkerFile is the immutable file to retain while this shell is supported.
func WorkerFile() (name, content string) { return workerPath[1:], worker }

// A page host can upgrade ahead of installed shells. Only explicitly
// packaged worker versions are eligible, never a path from a request.
func priorWorkers(dir fs.FS) (map[string]string, error) {
	files, err := fs.ReadDir(dir, ".")
	if err != nil {
		return nil, err
	}
	versions := make(map[string]string, len(files))
	for _, file := range files {
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() >= 128<<10 {
			return nil, errors.New("invalid archived worker file")
		}
		b, err := fs.ReadFile(dir, file.Name())
		if err != nil || !strings.HasPrefix(string(b), "const startPage = ") ||
			file.Name() != "sw-"+sum(string(b), base64.RawURLEncoding)+".js" {
			return nil, errors.New("invalid archived worker digest")
		}
		versions["/"+file.Name()] = string(b)
	}
	return versions, nil
}

var zoneName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
var pageName = regexp.MustCompile(`^[ha][a-z2-7]{26}$`)

// ValidLabel accepts only the role prefix and a random 130-bit identifier.
func ValidLabel(label string) bool { return pageName.MatchString(label) }

// ValidZones reserves space for the longest routing label in each zone.
func ValidZones(pages, gateway string) bool {
	return len(pages) <= 225 && len(gateway) <= 194 && zoneName.MatchString(pages) &&
		zoneName.MatchString(gateway) && pages != gateway &&
		!strings.HasSuffix(pages, "."+gateway) && !strings.HasSuffix(gateway, "."+pages)
}

// Handler requires separate DNS zones for static pages and transport.
func Handler(pages, gateway string) (http.Handler, error) {
	return WithArchive(pages, gateway, nil)
}

// WithArchive also serves workers pinned by previously released shells.
func WithArchive(pages, gateway string, dir fs.FS) (http.Handler, error) {
	if !ValidZones(pages, gateway) {
		return nil, errors.New("expected separate page and gateway zones")
	}
	var previous map[string]string
	if dir != nil {
		var err error
		if previous, err = priorWorkers(dir); err != nil {
			return nil, err
		}
	}
	_, rest, _ := strings.Cut(index, "<script>")
	js, _, _ := strings.Cut(rest, "</script>")
	policy := "default-src 'none'; base-uri 'none'; form-action 'none'; script-src 'sha256-" + sum(js, base64.StdEncoding) + "'; style-src 'unsafe-inline'; connect-src 'self'; worker-src 'self'; frame-ancestors "
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store, no-transform")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Origin-Agent-Cluster", "?1")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		label, ok := strings.CutSuffix(r.Host, "."+pages)
		body := previous[r.RequestURI]
		if r.RequestURI == workerPath {
			body = worker
		}
		if !ok || !ValidLabel(label) || r.RequestURI != "/" && body == "" || r.ContentLength != 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			h.Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.RequestURI != "/" {
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			h.Set("Content-Security-Policy", "default-src 'none'; connect-src https://*."+gateway+" 'self'")
		} else {
			ancestor := "'none'"
			if label[0] == 'a' {
				ancestor = "https://*." + pages
			}
			h.Set("Content-Security-Policy", policy+ancestor)
			h.Set("Content-Type", "text/html; charset=utf-8")
			body = index
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method == "GET" {
			// Embedded files and archived workers checked by digest, picked by exact path: nothing of the request.
			// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
			_, _ = w.Write([]byte(body))
		}
	}), nil
}
