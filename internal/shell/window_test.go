package shell

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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
			if tryWindow(platform, addr, "notes-2", func(b windowBrowser, page string) bool {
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
			if !tryWindow(platform, addr, "", func(b windowBrowser, page string) bool {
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
	for _, tc := range []struct{ addr, app string }{
		{"localhost:36721", ""}, {"127.0.0.2:36721", ""}, {"[::1]:36721", ""}, {"127.0.0.1:0", ""}, {"127.0.0.1:02", ""},
		{"127.0.0.1:65536", ""}, {"127.0.0.1:1/#launch=bad", ""},
		{addr, "app&launch=bad"}, {addr, "../escape"}, {addr, "shell"}, {addr, "--flag"},
	} {
		if tryWindow("darwin", tc.addr, tc.app, func(windowBrowser, string) bool {
			t.Fatal("attempted an app window for an invalid target")
			return true
		}) {
			t.Fatal("expected default browser")
		}
	}
}

func TestWindowChecksProfileWithoutSpendingTickets(t *testing.T) {
	e := newShell(t)
	client := launcherClient()
	defer client.CloseIdleConnections()
	probe := launcher{window: true}
	if _, err := launchTicket(t.Context(), client, e.s.addr, e.token, t.TempDir(), probe); !errors.Is(err, errWrongShell) {
		t.Fatal("window accepted another profile")
	}
	for range 64 {
		if ticket, err := launchTicket(t.Context(), client, e.s.addr, e.token, e.data, probe); err != nil || ticket != "" {
			t.Fatalf("expected a verified profile without a ticket: %v", err)
		}
	}
	e.s.launches.mu.Lock()
	defer e.s.launches.mu.Unlock()
	if len(e.s.launches.tickets) != 0 {
		t.Fatal("window launches left unused tickets")
	}
	if status, _ := e.s.browserReply(browserRequest{Op: "start"}, true, time.Now()); status != 200 {
		t.Fatalf("same-user browser start returned %d", status)
	}
}

func TestWindowBrowserFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake system opener is a shell script")
	}
	e := newShell(t)
	dir := t.TempDir()
	t.Chdir(dir)
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	const opener = `#!/bin/sh
test "$HOME" = "$PATH" && test "$DISPLAY" = ":5" &&
test -z "$WEBAPPS_SHELL_APPROVER_TOKEN$OPENAI_API_KEY$CODEX_HOME" &&
printf '%s' "$1" > "$HOME/tab"
`
	// Make Start fail synchronously. A script that exits 1 can still be
	// running when startWindow decides it handed off to a running browser.
	const failed = "#!/dev/null\n"
	for file, script := range map[string]string{name: opener, "browser": failed} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(script), 0700); err != nil { //nolint:gosec // executable stand-ins for the browser and system opener
			t.Fatal(err)
		}
	}
	previous := windowBrowsers[runtime.GOOS]
	t.Cleanup(func() { windowBrowsers[runtime.GOOS] = previous })
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("DISPLAY", ":5")
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_HOME"} {
		t.Setenv(key, "not-for-browser")
	}
	file := filepath.Join(dir, "sample.webapp")
	if err := os.WriteFile(file, zipOf(t, map[string]string{"app.json": `{"id":"sample"}`, "index.html": "sample"}), 0600); err != nil {
		t.Fatal(err)
	}
	const link = "webapps:example?query=test&fragment=#place"
	for i, tc := range []struct {
		useBrowser        bool
		app, what, suffix string
	}{
		{false, "demo", "", "&app=demo"},
		{true, "", "", ""},
		{false, "demo", link, "&app=demo&add=" + url.QueryEscape(link)},
		{false, "", file, "&offer="},
	} {
		// Each attempted browser leaves a distinct profile, even on failed start.
		windowBrowsers[runtime.GOOS] = []windowBrowser{{"test" + strconv.Itoa(i), filepath.Join(dir, "browser")}}
		t.Setenv("WEBAPPS_SHELL_APPROVER_TOKEN", e.token)
		launch := Open
		if tc.useBrowser {
			launch = OpenBrowser
		}
		if err := launch(t.Context(), e.s.addr, e.data, tc.app, tc.what); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile("tab")
		if err != nil {
			t.Fatal(err)
		}
		params, err := url.ParseQuery(strings.TrimPrefix(string(raw), e.base+"/#"))
		if err != nil {
			t.Fatal("bad launch parameters")
		}
		ticket := params.Get("launch")
		if tc.what == file {
			if params.Get("offer") == "" {
				t.Fatal("no private package offer")
			}
			tc.suffix += params.Get("offer")
		}
		if ticket == "" || strings.Contains(string(raw), e.token) || string(raw) != e.base+"/#launch="+ticket+tc.suffix {
			t.Fatal("expected one browser ticket and the original destination")
		}
		for _, want := range []int{200, 401} {
			res, _ := e.do("POST", "/shell/launch", "", map[string]string{"Authorization": "Bearer " + ticket})
			if res.StatusCode != want {
				t.Fatalf("browser ticket exchange returned %d, want %d", res.StatusCode, want)
			}
		}
	}
	profiles, err := filepath.Glob(filepath.Join(e.data, "window-test*-*"))
	if err != nil || len(profiles) != 1 || !strings.HasPrefix(filepath.Base(profiles[0]), "window-test0-") {
		t.Fatal("only opening an app without a file or link should try a window")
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
