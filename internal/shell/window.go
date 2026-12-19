package shell

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type windowBrowser struct{ name, path string }

// Only system installations. Never interpret a registry command, look up a
// browser on PATH, or use a browser's everyday personal profile.
var windowBrowsers = map[string][]windowBrowser{
	"darwin": {
		{"chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
		{"edge", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"},
		{"chromium", "/Applications/Chromium.app/Contents/MacOS/Chromium"},
		{"brave", "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"},
		{"vivaldi", "/Applications/Vivaldi.app/Contents/MacOS/Vivaldi"},
	},
	"windows": {
		{"edge", `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`},
		{"edge", `C:\Program Files\Microsoft\Edge\Application\msedge.exe`},
		{"chrome", `C:\Program Files\Google\Chrome\Application\chrome.exe`},
		{"chrome", `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`},
		{"chromium", `C:\Program Files\Chromium\Application\chrome.exe`},
		{"brave", `C:\Program Files\BraveSoftware\Brave-Browser\Application\brave.exe`},
		{"vivaldi", `C:\Program Files\Vivaldi\Application\vivaldi.exe`},
	},
	"linux": {
		{"chrome", "/usr/bin/google-chrome-stable"}, {"chrome", "/usr/bin/google-chrome"},
		{"edge", "/usr/bin/microsoft-edge-stable"}, {"edge", "/usr/bin/microsoft-edge"},
		{"chromium", "/usr/bin/chromium"}, {"chromium", "/usr/bin/chromium-browser"},
		{"brave", "/usr/bin/brave-browser"}, {"brave", "/usr/bin/brave-browser-stable"},
		{"vivaldi", "/usr/bin/vivaldi-stable"}, {"vivaldi", "/usr/bin/vivaldi"},
	},
}

// Build the address from checked fields. This window proves its account on
// the loopback socket, so the native launch ticket stays out of its arguments.
func tryWindow(platform, addr, app string, start func(windowBrowser, string) bool) bool {
	port, ok := strings.CutPrefix(addr, "127.0.0.1:")
	if !ok || strings.HasPrefix(port, "0") || !localAddr(addr) {
		return false
	}
	page := "http://" + addr + "/"
	if app != "" {
		if !appID.MatchString(app) || app == "shell" {
			return false
		}
		page += "#app=" + app
	}
	for _, browser := range windowBrowsers[platform] {
		if start(browser, page) {
			return true
		}
	}
	return false
}

// Use one child of the profile, excluding links and shared directories.
func windowProfile(data, account, browser string) string {
	abs, err := filepath.Abs(data)
	if err != nil || account == "" || strings.HasPrefix(abs, `\\`) {
		return ""
	}
	root, err := confinedRoot(abs)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	key := sha256.Sum256([]byte(account))
	dir := fmt.Sprintf("window-%s-%x", browser, key[:12])
	if err := root.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return ""
	}
	st, err := root.Lstat(dir)
	if err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return ""
	}
	return filepath.Join(abs, dir)
}

// Pass desktop session settings, never the shell's, connectors' or agents' credentials.
func windowEnv(env []string) []string {
	out := make([]string, 0, 16)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TMP", "TMPDIR", "TEMP", "TZ",
			"SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMDATA", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "USERNAME", "HOMEDRIVE", "HOMEPATH",
			"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "XDG_DATA_DIRS", "DBUS_SESSION_BUS_ADDRESS":
			out = append(out, entry)
		}
	}
	if runtime.GOOS != "windows" {
		out = append(out, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	}
	return out
}

func windowCommand(ctx context.Context, browser windowBrowser, dir, page string, env []string) *exec.Cmd {
	//nolint:gosec // G204: the executable is from the fixed system paths above, with separate arguments.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(context.WithoutCancel(ctx), browser.path, "--no-first-run", "--no-default-browser-check", "--user-data-dir="+dir, "--app="+page)
	cmd.Dir, cmd.Env = filepath.Dir(browser.path), windowEnv(env)
	if runtime.GOOS != "windows" {
		detach(cmd)
	}
	return cmd
}

func openWindow(ctx context.Context, data, addr, app string) bool {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return false
	}
	return tryWindow(runtime.GOOS, addr, app, func(browser windowBrowser, page string) bool {
		st, err := os.Stat(browser.path)
		if err != nil || !st.Mode().IsRegular() || runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0 {
			return false
		}
		u, err := user.Current()
		if err != nil {
			return false
		}
		dir := windowProfile(data, u.Uid, browser.name)
		if dir == "" {
			return false
		}
		return startWindow(windowCommand(ctx, browser, dir, page, os.Environ()))
	})
}

// A launcher can start and then reject the profile or fail to open a display.
// A clean exit can mean it handed the window to an existing browser process.
func startWindow(cmd *exec.Cmd) bool {
	if cmd.Start() != nil {
		return false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(500 * time.Millisecond):
		return true
	}
}
