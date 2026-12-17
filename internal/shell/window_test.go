package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Fake starts only: even on machines with browsers installed no UI is opened.
func TestWindowSelection(t *testing.T) {
	const addr = "127.0.0.1:37621"
	for _, platform := range []string{"windows", "darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			want := []string{"chrome", "edge", "chromium", "brave", "vivaldi"}
			if platform == "windows" {
				want[0], want[1] = want[1], want[0]
			}
			var attempts []string
			if tryWindow(platform, addr, "notes-2", "", func(b windowBrowser, page string) bool {
				if page != "http://"+addr+"/#app=notes-2" {
					t.Fatalf("unexpected app target %s", page)
				}
				switch platform {
				case "windows":
					if !strings.HasPrefix(b.path, `C:\Program Files\`) && !strings.HasPrefix(b.path, `C:\Program Files (x86)\`) {
						t.Fatal("outside Program Files")
					}
				case "darwin":
					if !strings.HasPrefix(b.path, "/Applications/") || !strings.Contains(b.path, ".app/Contents/MacOS/") {
						t.Fatal("outside Applications")
					}
				case "linux":
					if !strings.HasPrefix(b.path, "/usr/bin/") {
						t.Fatal("outside /usr/bin")
					}
				}
				attempts = append(attempts, b.name)
				return false
			}) || !slices.Equal(slices.Compact(attempts), want) {
				t.Fatalf("no browser starts, expected fallback after %v, attempted %v", want, attempts)
			}
			var winner string
			if !tryWindow(platform, addr, "", "", func(b windowBrowser, page string) bool {
				if winner != "" || page != "http://"+addr+"/" {
					t.Fatal("unexpected retry or home target")
				}
				if b.name == "brave" {
					winner = b.name
					return true
				}
				return false
			}) || winner != "brave" {
				t.Fatal("did not select the first working browser")
			}
		})
	}
	for _, tc := range []struct{ addr, app, what string }{
		{"localhost:36721", "", ""}, {"127.0.0.2:36721", "", ""}, {"[::1]:36721", "", ""}, {"127.0.0.1:0", "", ""}, {"127.0.0.1:02", "", ""},
		{"127.0.0.1:65536", "", ""}, {"127.0.0.1:1/#launch=bad", "", ""},
		{addr, "app&launch=bad", ""}, {addr, "../escape", ""}, {addr, "shell", ""}, {addr, "--flag", ""},
		{addr, "", "sample.webapp"}, {addr, "demo", "webapps:demo"}, {addr, "", "https://example.test/private"},
	} {
		if tryWindow("darwin", tc.addr, tc.app, tc.what, func(windowBrowser, string) bool {
			t.Fatal("attempted an app window for an invalid target or external handoff")
			return true
		}) {
			t.Fatal("expected default browser")
		}
	}
}

func TestWindowBrowserFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake system opener is a shell script")
	}
	dir := t.TempDir()
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	const opener = `#!/bin/sh
test "$1" = "http://127.0.0.1:37621/#app=notes" &&
test "$HOME" = "$PATH" && test "$DISPLAY" = ":5" &&
test -z "$WEBAPPS_SHELL_APPROVER_TOKEN$OPENAI_API_KEY$CODEX_HOME"
`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(opener), 0700); err != nil { //nolint:gosec // executable stand-in for the system opener
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("DISPLAY", ":5")
	for _, key := range []string{"WEBAPPS_SHELL_APPROVER_TOKEN", "OPENAI_API_KEY", "CODEX_HOME"} {
		t.Setenv(key, "not-for-browser")
	}
	if err := browse(t.Context(), "http://127.0.0.1:37621/#app=notes"); err != nil {
		t.Fatal(err)
	}
}

func TestWindowIsolation(t *testing.T) {
	data := filepath.Join(t.TempDir(), "My WebApps")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	dir := windowProfile(data, "account-a", "chrome")
	if dir == "" || filepath.Dir(dir) != data || windowProfile(data, "account-a", "chrome") != dir {
		t.Fatal("missing private persistent profile")
	}
	for _, other := range []string{windowProfile(data, "account-b", "chrome"), windowProfile(data, "account-a", "edge"), windowProfile(t.TempDir(), "account-a", "chrome")} {
		if other == "" || other == dir {
			t.Fatal("reused another account, browser or shell's profile")
		}
	}
	browser := windowBrowsers[runtime.GOOS]
	if len(browser) != 0 {
		page := "http://127.0.0.1:33027/"
		cmd := windowCommand(t.Context(), browser[0], dir, page, []string{"WEBAPPS_SHELL_APPROVER_TOKEN=not-for-browser", "ANTHROPIC_API_KEY=not-for-browser", "CODEX_HOME=not-for-browser", "PATH=not-for-browser", "LD_PRELOAD=not-for-browser", "DISPLAY=:5"})
		if cmd.Path != browser[0].path || !slices.Equal(cmd.Args[1:], []string{"--no-first-run", "--no-default-browser-check", "--user-data-dir=" + dir, "--app=" + page}) {
			t.Fatal("unexpected window arguments")
		}
		if !slices.Contains(cmd.Env, "DISPLAY=:5") || strings.Contains(strings.Join(cmd.Env, "\n"), "not-for-browser") || windowEnv(nil) == nil {
			t.Fatal("window inherited credentials or lost desktop settings")
		}
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation unavailable")
		}
		t.Fatal(err)
	}
	if windowProfile(data, "account-a", "chrome") != "" {
		t.Fatal("followed a browser profile link")
	}
}
