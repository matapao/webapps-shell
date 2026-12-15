package shell

// The shell's name, as the person calls it on their computer: WebApps until
// they name it otherwise in its settings. The name is kept in the data folder
// and given to what the person finds the shell by, where its installer put
// it: the macOS app (its folder's name, which Finder, Spotlight and Launchpad
// show), the Windows Start menu entry and the Linux menu entry. Whatever it is
// called, an installer finds the shell by what never changes: its bundle id,
// its AppId, its folder and its menu entry's file. As an installer puts back
// its own entry, WebApps, each start gives it the name again.

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"
)

// fileName is what a file's name may be on every system the shell runs on.
var fileName = regexp.MustCompile(`^[^/\\:*?"<>|\p{Cc}]+$`)

// DefaultName is the shell's name until the person names it.
const DefaultName = "WebApps"

// nameFile is the file in the program's folder, beside webapps-shell.exe, that
// tells the Windows uninstaller the Start menu entry's name.
const nameFile = "start-menu-name"

// namer gives the shell's name to where it is installed. Its places are found
// once, from the program's path as it started; the macOS app's moves with it.
type namer struct {
	mu   sync.Mutex
	data string
	exe  string // the program, as it started
	app  string // macOS: the .app it is in, or ""
}

func newNamer(data string) *namer {
	n := &namer{data: data}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		n.exe = exe
		n.app = appBundleOf(exe)
	}
	return n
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

// checkName is the name as it is kept, or why it can't be one: what a file
// name may be on each system, a line of its own, at most 60 characters.
func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("the name is empty")
	}
	if utf8.RuneCountInString(name) > 60 {
		return "", errors.New("the name is longer than 60 characters")
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return "", errors.New("the name starts or ends with a dot")
	}
	if !fileName.MatchString(name) {
		return "", errors.New(`the name has / \ : * ? " < > | or a control character, which a file's name can't have`)
	}
	return name, nil
}

// Name is the shell's name, as the person named it.
func (n *namer) Name() string {
	b, err := os.ReadFile(filepath.Join(n.data, "name"))
	if err != nil {
		return DefaultName
	}
	if name, err := checkName(string(b)); err == nil {
		return name
	}
	return DefaultName
}

// Named says whether the person has named it, even WebApps.
func (n *namer) Named() bool {
	return exists(filepath.Join(n.data, "name"))
}

// Set keeps a name checkName took, then gives it to where the shell is
// installed; an error says why that didn't take it.
func (n *namer) Set(name string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := os.WriteFile(filepath.Join(n.data, "name"), []byte(name+"\n"), 0o600); err != nil {
		return err
	}
	return n.give(name)
}

// Apply gives the kept name to where the shell is installed, as it starts:
// none until the person names it.
func (n *namer) Apply() error {
	if !n.Named() {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.give(n.Name())
}

// give names what the person finds the shell by, on this system.
func (n *namer) give(name string) error {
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
	if !exists(filepath.Join(dir, "unins000.exe")) {
		return nil // not installed by its setup: no entry of its own
	}
	// Setup checks the target and arguments and records the shortcut's exact bytes.
	// A changed or replaced link is no longer ours to move or remove.
	pin, err := os.ReadFile(filepath.Join(dir, "start-menu-sha256")) //nolint:gosec // fixed setup receipt beside the program
	if err != nil {
		return err
	}
	name, err = checkName(name)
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
	from := []string{DefaultName + ".lnk"}
	if b, err := os.ReadFile(filepath.Join(dir, nameFile)); err == nil { //nolint:gosec // fixed name beside the installed executable
		if before, err := checkName(string(b)); err == nil && before != DefaultName {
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
	root, err := confinedRoot(filepath.Dir(file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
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
	if current, err := root.Lstat(entry); err != nil || !os.SameFile(fi, current) {
		return errors.New("the launcher changed")
	}
	return atomicUpload(root, entry, strings.NewReader(strings.Join(lines, "\n")))
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// nameRoutes: the person's alone, never an app's.
func (s *shell) nameRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /shell/name", s.personal(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"name": s.namer.Name(), "named": s.namer.Named()})
	}))
	mux.HandleFunc("PUT /shell/name", s.personal(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": "the body is {\"name\": …}"})
			return
		}
		name, err := checkName(body.Name)
		if err != nil {
			writeJSON(w, 422, map[string]any{"error": err.Error()})
			return
		}
		// The name is kept even when its icon on the computer can't take it (an app only an administrator
		// renames): the person is told why.
		answer := map[string]any{"name": name}
		if err := s.namer.Set(name); err != nil {
			answer["error"] = err.Error()
		}
		writeJSON(w, 200, answer)
	}))
}
