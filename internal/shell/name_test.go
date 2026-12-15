package shell

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A name is what a file's name may be on each system, on one line.
func TestCheckName(t *testing.T) {
	for in, want := range map[string]string{"  Kontoret på Sogn ": "Kontoret på Sogn", "WebApps": "WebApps", "Robot 2": "Robot 2"} {
		if got, err := checkName(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "   ", "a/b", `a\b`, "a:b", "a\nb", ".hidden", "end.", "a|b", strings.Repeat("x", 61)} {
		if _, err := checkName(in); err == nil {
			t.Errorf("%q was taken", in)
		}
	}
}

// The macOS app is renamed beside where it is, never over another app.
func TestRenameApp(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "WebApps.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents", "Helpers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := appBundleOf(filepath.Join(app, "Contents", "Helpers", "webapps-shell")); got != app {
		t.Fatalf("bundle: %q", got)
	}
	if got := appBundleOf(filepath.Join(dir, "webapps-shell")); got != "" {
		t.Fatalf("a program in no app: %q", got)
	}
	to, err := renameApp(app, "Kontoret")
	if err != nil || to != filepath.Join(dir, "Kontoret.app") {
		t.Fatalf("renamed: %q %v", to, err)
	}
	if _, err := os.Stat(filepath.Join(to, "Contents", "Helpers")); err != nil {
		t.Fatal("the app didn't move with its name")
	}
	if err := os.Mkdir(filepath.Join(dir, "Taken.app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if same, err := renameApp(to, "Taken"); err == nil || same != to {
		t.Fatalf("over another app: %q %v", same, err)
	}
	if same, err := renameApp(to, "Kontoret"); err != nil || same != to {
		t.Fatalf("the same name: %q %v", same, err)
	}
}

// The Start menu entry the setup made is renamed, again after a setup makes
// it anew, and the uninstaller is told its name; a program no setup installed
// renames nothing.
func TestRenameShortcut(t *testing.T) {
	programs, dir := t.TempDir(), t.TempDir()
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(programs, "WebApps.lnk"))
	if err := renameShortcut(programs, dir, "Kontoret"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(programs, "Kontoret.lnk")); err == nil {
		t.Fatal("renamed without its setup")
	}
	write(filepath.Join(dir, "unins000.exe"))
	pin := fmt.Sprintf("%x", sha256.Sum256([]byte("x")))
	if err := os.WriteFile(filepath.Join(dir, "start-menu-sha256"), []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameShortcut(programs, dir, "Kontoret"); err != nil {
		t.Fatal(err)
	}
	only := func(want string) {
		t.Helper()
		entries, _ := os.ReadDir(programs)
		if len(entries) != 1 || entries[0].Name() != want {
			t.Fatalf("entries: %v, want only %s", entries, want)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, nameFile)); strings.TrimSuffix(want, ".lnk") != string(b) { //nolint:gosec // the test's own folder
			t.Fatalf("the uninstaller is told %q", b)
		}
	}
	only("Kontoret.lnk")
	write(filepath.Join(programs, "WebApps.lnk")) // a setup that updated it
	if err := renameShortcut(programs, dir, "Kontoret"); err != nil {
		t.Fatal(err)
	}
	only("Kontoret.lnk")
	if err := renameShortcut(programs, dir, "Robot"); err != nil {
		t.Fatal(err)
	}
	only("Robot.lnk")
	other := filepath.Join(programs, "Other.lnk")
	if err := os.WriteFile(other, []byte("another program"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameShortcut(programs, dir, "Other"); err == nil {
		t.Fatal("accepted an unrelated shortcut")
	}
	if b, _ := os.ReadFile(other); string(b) != "another program" { //nolint:gosec // test fixture
		t.Fatalf("changed another shortcut: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, nameFile)); string(b) != "Robot" { //nolint:gosec // test fixture
		t.Fatalf("recorded a name we do not own: %q", b)
	}
	if err := os.WriteFile(filepath.Join(dir, nameFile), []byte("Other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameShortcut(programs, dir, "New"); err != nil || exists(filepath.Join(programs, "New.lnk")) {
		t.Fatal("trusted the recorded name without checking the shortcut")
	}
}

// The menu entry's Name is the name, when the entry runs this program.
func TestRenameMenuEntry(t *testing.T) {
	file := filepath.Join(t.TempDir(), "webapps-shell.desktop")
	entry := "[Desktop Entry]\nType=Application\nName=WebApps\nComment=WebApps, in your browser\nExec=\"/home/p/.local/opt/webapps-shell/webapps-shell\" open\n"
	if err := os.WriteFile(file, []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameMenuEntry(file, "/elsewhere/webapps-shell", "Kontoret"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != entry { //nolint:gosec // the test's own folder
		t.Fatal("another program's entry renamed")
	}
	if err := renameMenuEntry(file, "/home/p/.local/opt/webapps-shell/webapps-shell", "Kontoret"); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(entry, "Name=WebApps", "Name=Kontoret", 1)
	if b, _ := os.ReadFile(file); string(b) != want { //nolint:gosec // the test's own folder
		t.Fatalf("entry: %s", b)
	}
}

// The person names the shell; an app can't, nor read its name.
func TestShellName(t *testing.T) {
	e := newShell(t)
	e.s.namer.exe, e.s.namer.app = "", "" // the test's program is installed nowhere
	if res, b := e.do("GET", "/shell/name", "", nil); res.StatusCode != 200 || b != `{"name":"WebApps","named":false}`+"\n" {
		t.Fatalf("name: %d %q", res.StatusCode, b)
	}
	if res, b := e.do("PUT", "/shell/name", `{"name":"a/b"}`, nil); res.StatusCode != 422 || !strings.Contains(b, "can't have") {
		t.Fatalf("a name with a slash: %d %s", res.StatusCode, b)
	}
	if res, b := e.do("PUT", "/shell/name", `{"name":" Kontoret "}`, nil); res.StatusCode != 200 || !strings.Contains(b, `"Kontoret"`) {
		t.Fatalf("named: %d %s", res.StatusCode, b)
	}
	if e.s.namer.Name() != "Kontoret" || !e.s.namer.Named() {
		t.Fatal("the name isn't kept")
	}
	app := map[string]string{"Authorization": "Bearer " + e.s.appToken("demo"), "Host": strings.TrimPrefix(e.s.appOrigin("demo"), "http://")}
	for _, m := range []string{"GET", "PUT"} {
		if res, _ := e.do(m, "/shell/name", `{"name":"Mine"}`, app); res.StatusCode != 404 {
			t.Fatalf("an app's %s: %d", m, res.StatusCode)
		}
	}
	if e.s.namer.Name() != "Kontoret" {
		t.Fatal("an app named it")
	}
}

// An app's folder is one plain name, never a path.
func TestFolderNames(t *testing.T) {
	s := &shell{data: t.TempDir()}
	for _, name := range []string{"goal-1", "Mappe på Sogn", "a.b"} {
		if _, err := s.folder("demo", name, true); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b", strings.Repeat("x", 129)} {
		if _, err := s.folder("demo", name, false); err == nil {
			t.Errorf("%q was taken", name)
		}
	}
	if _, err := s.folder("../x", "goal-1", false); err == nil {
		t.Error("an app that isn't one")
	}
}

func TestMenuEntryOwnership(t *testing.T) {
	dir := t.TempDir()
	exe := "/opt/apps 100%/$x/y\\z/\"quote/webapps-shell"
	line := `Exec="/opt/apps 100%%/\\$x/y\\\\z/\\"quote/webapps-shell" open %u`
	const header = "[Desktop Entry]\nName=WebApps\nName[nb]=WebApps\n"
	const actions = "\n[Desktop Action Open]\nName=WebApps\nExec=another\n"
	for _, test := range []struct {
		entry string
		owned bool
	}{
		{header + line + actions, true},
		{header + strings.Replace(line, "shell", "shell-other", 1), false},
		{header + "Exec=other " + line, false},
		{header + line + "\nExec=other", false},
		{header + line + "\n[Desktop Entry]\nName=another", false},
		{header + "Exec=other\n[Desktop Action Open]\n" + line, false},
	} {
		file := filepath.Join(dir, "webapps-shell.desktop")
		if err := os.WriteFile(file, []byte(test.entry), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := renameMenuEntry(file, exe, "New"); err != nil {
			t.Fatal(err)
		}
		want := test.entry
		if test.owned {
			want = strings.Replace(want, "Name=WebApps", "Name=New", 1)
		}
		if b, err := os.ReadFile(file); err != nil || string(b) != want { //nolint:gosec // desktop entry in this test’s temporary directory
			t.Fatalf("desktop changed unexpectedly: %q %v", b, err)
		}
	}
	target, linked := filepath.Join(dir, "source.desktop"), filepath.Join(dir, "link.desktop")
	if err := os.WriteFile(target, []byte(header+line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linked); err != nil {
		t.Skip("cannot create a symlink here")
	}
	if err := renameMenuEntry(linked, exe, "New"); err == nil {
		t.Fatal("accepted linked launcher")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != header+line { //nolint:gosec // target in this test's temporary directory
		t.Fatalf("renamed link target: %v", err)
	}
}
