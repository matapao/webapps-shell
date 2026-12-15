package shell

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/matapao/indre"
)

// DefaultData is where the shell keeps its data when not told: the person's
// config folder, and on Windows their local one, which never roams to a
// network folder (an agent's folder there wouldn't start in cmd.exe).
func DefaultData() string {
	where := os.UserConfigDir
	if runtime.GOOS == "windows" {
		where = os.UserCacheDir // %LocalAppData%
	}
	dir, err := where()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "webapps-shell")
}

// Open asks the host for a single-use ticket, starting the installed
// executable when needed. Only the browser receives the launch URL.
func Open(ctx context.Context, addr, data, app, what string) error {
	bundles, err := bundledApps()
	if err != nil {
		return err
	}
	o := indre.Options{Addr: addr, Data: data, Bundles: bundles}
	file := ""
	if st, err := os.Stat(what); err == nil && st.Mode().IsRegular() {
		file = what
	}
	result, err := o.Launch(ctx, file, func(ctx context.Context, fromEnv string) error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		logf, _ := os.OpenFile(filepath.Join(data, "shell.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the log in the shell's data folder
		// The shell itself, started to outlive this command.
		// Only this executable, with fixed flags and separate arguments, can be launched.
		// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "serve", "-addr", addr, "-data", data) //nolint:gosec // the shell's own program
		if fromEnv != "" {
			cmd.Env = append(os.Environ(), "WEBAPPS_SHELL_APPROVER_TOKEN="+fromEnv)
		}
		if logf != nil {
			defer func() { _ = logf.Close() }()
			cmd.Stdout, cmd.Stderr = logf, logf
		}
		detach(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	})
	if errors.Is(err, indre.ErrWrongShell) && webAppsAt(ctx, addr) {
		return errors.New("another WebApps is already running, perhaps an older one: restart the computer, then open WebApps again")
	}
	if err != nil {
		return err
	}
	return browse(ctx, launchURL(addr, app, what, result))
}

func launchURL(addr, app, what string, result indre.Launch) string {
	page := "http://" + addr + "/#launch=" + url.QueryEscape(result.Ticket)
	if app != "" {
		page += "&app=" + url.QueryEscape(app)
	}
	if result.Offer != "" {
		page += "&offer=" + url.QueryEscape(result.Offer)
	} else if what != "" {
		page += "&add=" + url.QueryEscape(what)
	}
	return page
}

// Both startup and the handover check use the same installer layout.
func bundledApps() ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	dir := filepath.Dir(self)
	places := []string{filepath.Join(dir, "apps")}
	// The macOS app carries it in its Resources, beside Helpers where the
	// program is: only there, never a folder beside some other program's.
	if runtime.GOOS == "darwin" && appBundleOf(self) != "" {
		places = append(places, filepath.Join(dir, "..", "Resources", "apps"))
	}
	return places, nil
}

// webAppsAt says whether a WebApps page answers at addr: one of another data
// folder, or an older one, from before the launcher proved which one it is.
func webAppsAt(ctx context.Context, addr string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/shell/", nil)
	if err != nil {
		return false
	}
	c := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	head, err := io.ReadAll(io.LimitReader(res.Body, 4096)) // its stylesheet is linked in the page's head
	return err == nil && res.StatusCode == http.StatusOK && strings.Contains(string(head), `href="/shell/shell.css"`)
}

func browse(ctx context.Context, page string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "open", page).Run() //nolint:gosec // the shell's own address, opened in the person's browser
	case "windows":
		return exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", page).Run() //nolint:gosec // the shell's own address, as above
	default:
		return exec.CommandContext(ctx, "xdg-open", page).Run() //nolint:gosec // the shell's own address, as above
	}
}
