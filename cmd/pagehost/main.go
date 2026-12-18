// Command pagehost serves the fixed first page behind an HTTPS proxy.
package main

import (
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/matapao/webapps-shell/internal/pagehost"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:8080", "HTTP address behind the page host TLS proxy")
	pages := flag.String("pages", "", "zone for the per-origin static pages")
	gateway := flag.String("gateway", "", "gateway certificate zone")
	archive := flag.String("archive", "", "directory of reviewed workers from earlier releases")
	export := flag.Bool("export-worker", false, "check the archive and save the current worker in this directory, then exit")
	flag.Parse()
	var previous fs.FS
	if *archive != "" {
		previous = os.DirFS(*archive)
	}
	handler, err := pagehost.WithArchive(*pages, *gateway, previous)
	if err != nil {
		log.Fatal(err)
	}
	if *export {
		if err := saveWorker(); err != nil {
			log.Fatal(err)
		}
		return
	}
	server := &http.Server{Addr: *addr, Handler: handler, DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func saveWorker() error {
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name, content := pagehost.WorkerFile()
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}
