package shell

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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

func TestDesktopTracksMovedBundle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the macOS desktop moves the bundle")
	}
	dir := t.TempDir()
	d := &desktop{app: filepath.Join(dir, "WebApps.app")}
	if err := os.Mkdir(d.app, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Kontoret", "Robot"} {
		if err := d.apply(name); err != nil {
			t.Fatal(err)
		}
		if d.app != filepath.Join(dir, name+".app") {
			t.Fatalf("renamed to %q, still tracking %q", name, d.app)
		}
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
	if err := renameShortcut(programs, dir, "New"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(programs, "New.lnk")); !os.IsNotExist(err) {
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

func TestMenuEntryDirectorySymlink(t *testing.T) {
	dir := t.TempDir()
	linked := filepath.Join(t.TempDir(), "applications")
	if err := os.Symlink(dir, linked); err != nil {
		t.Skip("cannot create a symlink here")
	}
	const exe = "/opt/webapps-shell"
	const entry = "[Desktop Entry]\nName=WebApps\nExec=\"/opt/webapps-shell\" open %u\n"
	const file = "webapps-shell.desktop"
	if err := os.WriteFile(filepath.Join(dir, file), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameMenuEntry(filepath.Join(linked, file), exe, "New"); err == nil {
		t.Fatal("accepted a symlinked menu directory")
	}
	if b, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(b) != entry { //nolint:gosec // fixture in this test's temporary directory
		t.Fatalf("changed a launcher via a symlinked directory: %q %v", b, err)
	}
}
