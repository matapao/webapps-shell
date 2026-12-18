package shell

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The fixture supplies the identity the encrypted channel authenticates.
// Exercise the actual shell routes and both shipped clients, including
// revocation while a stream is open.
func TestDeviceRoomStream(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	wy := grantDemoDevice(rm)
	rm.conf.Wrap = zone
	wy.proof = "key:verified"
	rm.bindAppLocked(wy.proof, pass{device: "phone", app: "demo", revision: 1})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != roomsPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Upgrade") == "websocket" {
			local := e.s.appOrigin("demo")
			r.Host = strings.TrimPrefix(local, "http://")
			r.Header.Set("Origin", local)
			e.h.ServeHTTP(w, r)
			return
		}
		r.Host = remoteName
		r.Header.Set("Origin", wy.origin)
		r = r.WithContext(withRoomDevice(r.Context(), []byte("verified")))
		rm.serveApp(w, r, e.h, "demo", wy)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	srv := httptest.NewUnstartedServer(handler)
	srv.Config = rm.deviceServer(ctx, handler)
	srv.Start()
	defer srv.Close()

	for _, method := range []string{"GET", "POST"} {
		headers := map[string]string{"Host": strings.TrimPrefix(e.s.appOrigin("demo"), "http://"),
			"Accept": "application/octet-stream", "Content-Type": "application/octet-stream"}
		if res, _ := e.do(method, roomsPath, "", headers); res.StatusCode < 400 {
			t.Fatalf("unwrapped request started a device stream: %d", res.StatusCode)
		}
	}

	cmd := exec.CommandContext(ctx, "node", "testdata/room-stream.mjs")
	cmd.Stdin = strings.NewReader(srv.URL + "\n" + wy.origin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(out).ReadString('\n')
	if line == "connected\n" {
		if res, _ := e.do("DELETE", "/shell/remote/devices/phone", `{"revision":1}`, nil); res.StatusCode != 204 {
			t.Errorf("revocation returned %d", res.StatusCode)
			cancel()
		}
	}
	if err := cmd.Wait(); err != nil || readErr != nil || line != "connected\n" {
		t.Fatalf("room clients: %v, %v: %s", err, readErr, stderr.String())
	}
}
