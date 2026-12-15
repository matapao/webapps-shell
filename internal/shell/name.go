package shell

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/matapao/indre"
)

// nameFile is the file in the program's folder, beside webapps-shell.exe, that
// tells the Windows uninstaller the Start menu entry's name.
const nameFile = "start-menu-name"

// An installer restores its default entry on update. Each startup finds
// the installed program again. On macOS its bundle moves with each rename.
type desktop struct {
	exe string
	app string
}

func desktopNamer() func(string) error {
	n := &desktop{}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		n.exe = exe
		n.app = appBundleOf(exe)
	}
	return n.apply
}

// appBundleOf is the .app a program in its Contents/Helpers is, or "".
func appBundleOf(exe string) string {
	helpers := filepath.Dir(exe)
	contents := filepath.Dir(helpers)
	app := filepath.Dir(contents)
	if filepath.Base(helpers) != "Helpers" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(app, ".app") {
		return ""
	}
	return app
}

func (n *desktop) apply(name string) error {
	switch runtime.GOOS {
	case "darwin":
		if n.app == "" {
			return nil
		}
		app, err := renameApp(n.app, name)
		if err == nil {
			n.app = app
		}
		return err
	case "windows":
		programs := os.Getenv("APPDATA")
		if n.exe == "" || programs == "" {
			return nil
		}
		return renameShortcut(filepath.Join(programs, "Microsoft", "Windows", "Start Menu", "Programs"), filepath.Dir(n.exe), name)
	default:
		if n.exe == "" {
			return nil
		}
		apps := os.Getenv("XDG_DATA_HOME")
		if apps == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			apps = filepath.Join(home, ".local", "share")
		}
		return renameMenuEntry(filepath.Join(apps, "applications", "webapps-shell.desktop"), n.exe, name)
	}
}

// renameApp moves the macOS app to <name>.app beside it, and is where it is
// now. An app installed for every user is in /Applications, which only an
// administrator changes: the person renames it in Finder.
func renameApp(app, name string) (string, error) {
	to := filepath.Join(filepath.Dir(app), name+".app")
	if to == app {
		return app, nil
	}
	if _, err := os.Lstat(to); err == nil {
		return app, fmt.Errorf("%s is already there: name it otherwise", to)
	}
	if err := os.Rename(app, to); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return app, fmt.Errorf("%s is installed for every user, so only an administrator renames it: rename it in Finder", app)
		}
		return app, err
	}
	return to, nil
}

// renameShortcut names the Start menu entry the installer made (WebApps.lnk)
// or the one named before, in the person's own Start menu, and tells the
// uninstaller its name, in the program's folder (dir).
func renameShortcut(programs, dir, name string) error {
	if _, err := os.Stat(filepath.Join(dir, "unins000.exe")); errors.Is(err, fs.ErrNotExist) {
		return nil // not installed by its setup: no entry of its own
	} else if err != nil {
		return err
	}
	// Setup checks the target and arguments and records the shortcut's exact bytes.
	// A changed or replaced link is no longer ours to move or remove.
	pin, err := os.ReadFile(filepath.Join(dir, "start-menu-sha256")) //nolint:gosec // fixed setup receipt beside the program
	if err != nil {
		return err
	}
	name, err = indre.CheckName(name)
	if err != nil {
		return err
	}
	menu, err := os.OpenRoot(programs)
	if err != nil {
		return err
	}
	defer func() { _ = menu.Close() }()
	to := name + ".lnk"
	ours := func(path string) bool {
		st, e := menu.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			return false
		}
		data, e := menu.ReadFile(path)
		return e == nil && strings.EqualFold(string(pin), fmt.Sprintf("%x", sha256.Sum256(data)))
	}
	if _, err := menu.Lstat(to); err == nil && !ours(to) {
		return fmt.Errorf("%s already belongs to another program", to)
	}
	from := []string{indre.DefaultName + ".lnk"}
	if b, err := os.ReadFile(filepath.Join(dir, nameFile)); err == nil { //nolint:gosec // fixed name beside the installed executable
		if before, err := indre.CheckName(string(b)); err == nil && before != indre.DefaultName {
			from = append(from, before+".lnk")
		}
	}
	for _, f := range from {
		if strings.EqualFold(f, to) || !ours(f) {
			continue
		}
		if !ours(to) {
			// Link fails atomically if anything else claimed the name after our check.
			if err := menu.Link(f, to); err != nil {
				return err
			}
		}
		if err := menu.Remove(f); err != nil {
			return err
		}
	}
	if !ours(to) {
		return nil // no verified shortcut to rename
	}
	return os.WriteFile(filepath.Join(dir, nameFile), []byte(name), 0o600)
}

// desktopExec matches desktop_quote in the Linux installer. Backslashes
// escape once in the desktop entry and once in the quoted argument.
func desktopExec(exe string) string {
	escape := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", "$", `\\$`, "%", "%%")
	return `Exec="` + escape.Replace(exe) + `" open`
}

// Only the installer's single main section may be renamed. Action entries,
// translated names and launchers for other programs are left alone.
func renameMenuEntry(file, exe, name string) error {
	// Pin the installer directory before reading or replacing its entry.
	dir := filepath.Dir(file)
	st, err := os.Lstat(dir) //nolint:gosec // inspect the menu directory before opening a root and verifying its identity
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fs.ErrPermission
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(st, opened) {
		return fs.ErrPermission
	}
	entry := filepath.Base(file)
	fi, err := root.Lstat(entry)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return errors.New("unexpected desktop entry")
	}
	b, err := root.ReadFile(entry)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	want := desktopExec(exe)
	inMain, found, ours := false, false, false
	index := -1
	for i, line := range lines {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "[") {
			inMain = l == "[Desktop Entry]"
			if inMain && found {
				return nil
			}
			found = found || inMain
			continue
		}
		if !inMain {
			continue
		}
		key, _, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Exec":
			// The original launcher had no %u.
			if ours || (l != want && l != want+" %u") {
				return nil
			}
			ours = true
		case "Name":
			if index >= 0 {
				return nil
			}
			index = i
		}
	}
	if !ours || index < 0 || lines[index] == "Name="+name {
		return nil
	}
	lines[index] = "Name=" + name
	// Publish only a complete entry, under the same directory handle.
	tmp := ".writing-" + rand.Text()
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = out.WriteString(strings.Join(lines, "\n"))
	if err = errors.Join(err, out.Close()); err == nil {
		if current, e := root.Lstat(entry); e != nil || !os.SameFile(fi, current) {
			err = errors.New("the launcher changed")
		} else {
			err = root.Rename(tmp, entry)
		}
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}
