package shell

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only the two homes receive the preview marker. The phone sees just demo,
// with the same build and installation as the computer.
func (r *remoteEnv) previewBuilds() (string, string) {
	r.t.Helper()
	type entry struct{ ID, Build, Installation string }
	var local, phone struct{ Apps []entry }
	res, body := r.do("GET", "/shell/apps", "", nil)
	if res.StatusCode != 200 || json.Unmarshal([]byte(body), &local) != nil || len(local.Apps) != 2 {
		r.t.Fatal("computer's app list")
	}
	st, body, _ := r.home("GET", "/shell/apps", "", r.seat())
	if st != 200 || json.Unmarshal([]byte(body), &phone) != nil || len(phone.Apps) != 1 {
		r.t.Fatal("phone's app list")
	}
	demo, other := local.Apps[0], local.Apps[1]
	if demo.ID != "demo" || demo.Installation != "" || demo != phone.Apps[0] || other.ID != "other" ||
		demo.Build == "" || other.Build == "" || demo.Build == other.Build {
		r.t.Fatal("unexpected build or installation")
	}
	return demo.Build, other.Build
}

// Two independently authenticated pages fetch the same installation after each
// edit. Keep the original phone session and app origin throughout.
func TestMCPEditAcrossDevices(t *testing.T) {
	r := newRemoteControl(t)
	code, _ := r.code()
	if r.pair(code) != http.StatusSeeOther {
		t.Fatal("pairing")
	}
	r.approve()
	if r.open("demo") != remoteName || r.open("other") != "" {
		t.Fatal("unexpected device access")
	}
	st, _, h := r.get("GET", "/", "", nil)
	token, ok := strings.CutPrefix(h.Get("Location"), "/apps/demo/#token=")
	if st != http.StatusFound || !ok || token == "" {
		t.Fatal("missing phone session")
	}
	phone := map[string]string{"Authorization": "Bearer " + token}
	previous, other := r.previewBuilds()
	checkBuild := func(changed bool) {
		t.Helper()
		build, untouched := r.previewBuilds()
		if (build != previous) != changed || untouched != other {
			t.Fatalf("unexpected preview change (want demo changed: %t)", changed)
		}
		previous = build
	}
	checkBuild(false)
	if res, body := r.do("GET", "/shell/apps", "", r.as("demo", nil)); res.StatusCode != 200 || strings.Contains(body, `"build":`) {
		t.Fatal("app must not receive the build marker")
	}
	if status, body, _ := r.at(homeName, "GET", "/shell/public", "", nil); status != 200 || strings.Contains(body, `"build":`) {
		t.Fatal("public home must not receive the build marker")
	}
	const state = "/shell/apps/demo/state"
	const saved = `{"score":7}`
	if res, _ := r.do("PUT", state, saved, r.as("demo", map[string]string{"If-Match": documentETag([]byte("null"))})); res.StatusCode != http.StatusNoContent {
		t.Fatalf("save: %d", res.StatusCode)
	}
	localHost := r.as("demo", nil)["Host"]
	check := func(want string) {
		t.Helper()
		const path = "/apps/demo/"
		var both sync.WaitGroup
		for _, page := range []struct {
			client           *http.Client
			url, host, cache string
		}{
			{http.DefaultClient, r.base + path, localHost, "no-cache"},
			{r.device, "https://" + remoteName + path, remoteName, "no-store"},
		} {
			req, err := http.NewRequestWithContext(t.Context(), "GET", page.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = page.host
			both.Go(func() {
				res, err := page.client.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = res.Body.Close() }()
				b, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != 200 || string(b) != want || res.Header.Get("Cache-Control") != page.cache {
					t.Errorf("%s: status %d, cache %q, body %q, error %v", page.host, res.StatusCode, res.Header.Get("Cache-Control"), b, err)
				}
			})
		}
		both.Wait()
		if status, b, _ := r.get("GET", state, "", phone); status != 200 || b != saved {
			t.Fatalf("phone lost its document after editing: %d %s", status, b)
		}
	}
	check("<p>demo</p>")
	checkBuild(false)

	// Connect the MCP SDK using OAuth on the control edge. Like Settings,
	// start without app access and then grant management of just this app.
	res, b := r.do("POST", "/shell/remote/assistants/connect", `{"label":"Editor"}`, nil)
	var connection struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &connection) != nil {
		t.Fatal("connection refused")
	}
	editor, _ := r.controlChat(t, connection.URL, connection.Code, "")
	const update = "<p>from the editor</p>"
	edit := map[string]any{"app": "demo", "files": []map[string]string{{"path": "index.html", "text": update}}}
	if _, bad := call(t, editor, "deploy_app", edit); !bad {
		t.Fatal("edited without a grant")
	}
	view, _ := r.s.remoteView()
	chats, _ := view["assistants"].([]Assistant)
	if len(chats) != 1 {
		t.Fatal("missing editor")
	}
	grant := "/shell/remote/assistants/" + chats[0].ID + "/apps"
	if res, _ := r.do("POST", grant, `{"version":1,"manage":["demo"]}`, nil); res.StatusCode != 200 {
		t.Fatalf("grant: %d", res.StatusCode)
	}
	if text, bad := call(t, editor, "read_app", map[string]any{"app": "demo", "path": "index.html"}); bad || !strings.Contains(text, "<p>demo</p>") {
		t.Fatal("editor could not read the original page")
	}
	if _, bad := call(t, editor, "read_app", map[string]any{"app": "other"}); !bad {
		t.Fatal("editor reached an unselected app")
	}
	original := head(r.data, "demo")
	checkBuild(false)
	if text, bad := call(t, editor, "deploy_app", edit); bad {
		t.Fatalf("deploy: %s", text)
	}
	checkBuild(true)
	check(update)
	if text, bad := call(t, editor, "deploy_app", edit); bad {
		t.Fatalf("repeat deployment: %s", text)
	}
	checkBuild(false)
	if text, bad := call(t, editor, "restore_version", map[string]any{"app": "demo", "revision": original}); bad {
		t.Fatalf("restore: %s", text)
	}
	checkBuild(true)
	check("<p>demo</p>")

	// A trusted local MCP client updates the same folder installation.
	local, err := mcp.NewClient(&mcp.Implementation{Name: "local-editor", Version: "1"}, nil).Connect(t.Context(), r.mcpTransport(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	folder := t.TempDir()
	if err := copyTree(appDir(r.data, "demo"), folder); err != nil {
		t.Fatal(err)
	}
	const installed = "<p>from the local folder</p>"
	if err := os.WriteFile(filepath.Join(folder, "index.html"), []byte(installed), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, bad := call(t, local, "install_app", map[string]any{"folder": folder}); bad {
		t.Fatalf("install: %s", text)
	}
	checkBuild(true)
	if text, bad := call(t, local, "install_app", map[string]any{"folder": folder}); bad {
		t.Fatalf("repeat install: %s", text)
	}
	checkBuild(false)
	if res, _ := r.do("POST", grant, `{"version":2,"manage":[]}`, nil); res.StatusCode != 200 {
		t.Fatalf("revoke: %d", res.StatusCode)
	}
	if _, bad := call(t, editor, "deploy_app", edit); !bad {
		t.Fatal("edited after revocation")
	}
	check(installed)
	checkBuild(false)
	for host, header := range map[string]map[string]string{remoteName: phone, deviceName: r.seat(), homeName: nil, pubName: nil} {
		if status, _, _ := r.at(host, "GET", "/mcp", "", header); status != 404 {
			t.Errorf("MCP exposed at %s: %d", host, status)
		}
	}
}
