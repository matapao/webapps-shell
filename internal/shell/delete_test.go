package shell

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const deleteVersion = "X-WebApps-Installation"

func (e *shellEnv) deleteRequest(id string) (string, map[string]string) {
	return `{"confirm":true,"build":"` + e.s.appAccess(id).build + `"}`, map[string]string{deleteVersion: metaOf(e.data, id).Installation}
}

func TestDeleteAppOwner(t *testing.T) {
	e := newShell(t)
	const path = "/shell/apps/demo"
	body, headers := e.deleteRequest("demo")
	for _, h := range []map[string]string{nil, {deleteVersion: "old"}, e.as("demo", headers)} {
		if res, _ := e.do("DELETE", path, body, h); res.StatusCode < 400 {
			t.Fatal("missing, stale or app authority accepted")
		}
	}
	for _, bad := range []string{
		`{}`, `{"confirm":true}`, strings.Replace(body, "true", "false", 1),
		strings.Replace(body, "true", `true,"confirm":true`, 1), body + "{}",
		strings.Replace(body, "true", `true,"other":true`, 1),
	} {
		if res, _ := e.do("DELETE", path, bad, headers); res.StatusCode < 400 {
			t.Fatalf("invalid deletion accepted: %s", bad)
		}
	}
	// The device edit proxy forwards only selected operations. Even a
	// forwarded request with the owner's credential must fail here.
	d := &Device{ID: "phone", Revision: 1, Apps: []string{"demo"}, Edit: true, Approved: true, Added: time.Now()}
	rm := e.s.remote
	rm.devices[d.ID], rm.next = d, e.h
	req := httptest.NewRequestWithContext(t.Context(), "DELETE", e.base+path, strings.NewReader(body))
	req.Header.Set(deleteVersion, headers[deleteVersion])
	req.Header.Set("Authorization", "Bearer "+e.token)
	w := httptest.NewRecorder()
	rm.seatEdit(w, req, d, path)
	if w.Code != http.StatusNotFound {
		t.Fatal("edit seat forwarded deletion")
	}
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), deviceKey{}, d)))
	if w.Code < 400 {
		t.Fatal("accepted a device edit")
	}
	req.Header.Add(deleteVersion, headers[deleteVersion])
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	if w.Code < 400 {
		t.Fatal("accepted duplicate installation headers")
	}
	for _, spec := range []turnSpec{{App: "demo"}, {App: "shell", Make: "demo"}} {
		ts := e.s.turns
		ts.mu.Lock()
		ts.byID["busy"] = &turn{spec: spec}
		ts.mu.Unlock()
		res, _ := e.do("DELETE", path, body, headers)
		ts.mu.Lock()
		delete(ts.byID, "busy")
		ts.mu.Unlock()
		if res.StatusCode != 409 {
			t.Fatalf("deletion during work: %d", res.StatusCode)
		}
	}
	revMu.Lock()
	e.s.published("demo", "new-version", nil)
	revMu.Unlock()
	if res, _ := e.do("DELETE", path, body, headers); res.StatusCode != 409 || !e.s.activeApp("demo") {
		t.Fatal("a stale confirmation could remove the new build")
	}
}

func TestDeleteAppLinkedParent(t *testing.T) {
	e := newShell(t)
	dir := filepath.Join(e.data, "state")
	backupWrite(t, filepath.Join(dir, "demo.json"), "42")
	if err := os.Rename(dir, dir+"-other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-other", dir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := e.s.resetApp("demo"); err == nil || !e.s.activeApp("demo") {
		t.Fatal("deletion accepted a redirected data folder")
	}
	backupCheck(t, filepath.Join(dir+"-other", "demo.json"), "42")
}

func TestDeleteAppRollback(t *testing.T) {
	e := newShell(t)
	e.save("demo", `{"kept":true}`)
	before, token := head(e.data, "demo"), e.s.appToken("demo")
	// Device grants cannot be retired on disk.
	if err := os.MkdirAll(filepath.Join(e.s.remote.dir, "state.json"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := e.s.resetApp("demo"); err == nil {
		t.Fatal("succeeded despite a device save failure")
	}
	backupCheck(t, filepath.Join(appDir(e.data, "demo"), "index.html"), "<p>demo</p>")
	if head(e.data, "demo") != before || e.s.appToken("demo") != token || e.s.g.Node("demo_send") == nil {
		t.Fatal("lost history, identity or tools during rollback")
	}
	if res, b := e.do("GET", "/shell/apps/demo/state", "", e.as("demo", nil)); res.StatusCode != 200 || !strings.Contains(b, "kept") {
		t.Fatal("app cannot read its original document after rollback")
	}
}

func TestDeleteAppCleanupPending(t *testing.T) {
	e := newShell(t)
	e.save("demo", `{"secret":"old"}`)
	st := e.s.state("demo")
	file := journal(e.data, "demo")
	// Block the final rename. The deletion is committed, so the original
	// app must stay gone and the owner must be told to retry cleanup.
	if err := os.Mkdir(file+".deleted", 0700); err != nil {
		t.Fatal(err)
	}
	body, headers := e.deleteRequest("demo")
	res, b := e.do("DELETE", "/shell/apps/demo", body, headers)
	if res.StatusCode != 202 || !strings.Contains(b, `"cleanupPending":true`) || !st.retired || e.s.activeApp("demo") {
		t.Fatalf("pending cleanup: %d %s", res.StatusCode, b)
	}
	if err := os.Remove(file + ".deleted"); err != nil {
		t.Fatal(err)
	}
	if err := recoverUpdates(e.data); err != nil || e.s.activeApp("demo") {
		t.Fatal("failed to finish cleanup", err)
	}
}

func TestDeleteAppRecovery(t *testing.T) {
	e := newShell(t)
	oldOrigin, oldToken := e.s.appOrigin("demo"), e.s.appToken("demo")
	if err := e.s.resetApp("demo"); err != nil {
		t.Fatal(err)
	}
	// Reproduce a stop after the commit decision but before the old files
	// were fully removed. Recovery must finish deleting, never roll back.
	file := journal(e.data, "demo")
	if err := os.Rename(file+".deleted", file); err != nil {
		t.Fatal(err)
	}
	paths := []string{file + ".git-state"}
	for _, path := range transactionPaths(e.data, "demo") {
		paths = append(paths, path+".previous")
	}
	for _, path := range paths {
		backupWrite(t, filepath.Join(path, "old"), "private")
	}
	backupWrite(t, filepath.Join(appDir(e.data, "other")+".previous", "file"), "keep")
	if err := recoverUpdates(e.data); err != nil {
		t.Fatal(err)
	}
	for _, path := range append(paths, file) {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("old files survived cleanup: %v", err)
		}
	}
	backupCheck(t, filepath.Join(appDir(e.data, "other")+".previous", "file"), "keep")
	if err := os.Remove(metaFile(e.data)); err != nil {
		t.Fatal(err)
	}
	app, err := newApp(e.data, "Demo")
	if err != nil || app.ID != "demo" {
		t.Fatal("failed to create a new app", err)
	}
	if e.s.appOrigin(app.ID) == oldOrigin || e.s.appToken(app.ID) == oldToken || !e.s.activeApp(app.ID) {
		t.Fatal("a missing settings file revived the deleted app's identity or prevented a fresh installation")
	}
}

func TestDeleteShippedApp(t *testing.T) {
	e := newShell(t)
	shipped := t.TempDir()
	dir := filepath.Join(shipped, "bundled")
	write := func(version string) {
		backupWrite(t, filepath.Join(dir, "app.json"), `{"id":"bundled","version":"`+version+`","editable":false}`)
	}
	backupWrite(t, filepath.Join(dir, "index.html"), "bundled")
	write("1.0.0")
	if added, err := scanShipped(e.data, shipped, e.s.srv, nil); err != nil || len(added) != 1 || !metaOf(e.data, "bundled").Maker {
		t.Fatal("could not install maker-locked app", err)
	}
	body, headers := e.deleteRequest("bundled")
	if res, b := e.do("DELETE", "/shell/apps/bundled", body, headers); res.StatusCode != 204 {
		t.Fatalf("delete maker-locked app: %d %s", res.StatusCode, b)
	}
	for _, version := range []string{"1.0.0", "2.0.0"} {
		write(version)
		if pending, err := scanShipped(e.data, shipped, nil, nil); err != nil || len(pending) != 0 {
			t.Fatal("launcher planned an unwanted install", err)
		}
		if added, err := scanShipped(e.data, shipped, e.s.srv, nil); err != nil || len(added) != 0 || e.s.activeApp("bundled") {
			t.Fatal("startup brought a deleted app back", err)
		}
	}
	if _, err := installFolder(e.data, dir, nil); err != nil || !e.s.activeApp("bundled") {
		t.Fatal("explicit install failed", err)
	}
	// A stale tab with the old installation cannot remove a fresh copy,
	// even if it learns the current build.
	current, _ := e.deleteRequest("bundled")
	if res, _ := e.do("DELETE", "/shell/apps/bundled", current, headers); res.StatusCode != 409 {
		t.Fatalf("stale installation: %d", res.StatusCode)
	}
	if err := e.s.resetApp("bundled"); err != nil {
		t.Fatal(err)
	}
}
