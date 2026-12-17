package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const reviewGrant = `"https":[{"name":"private-name","method":"POST","url":"https://api.example.test:8443/private-path?token=private-value"}]`

func TestNetworkReviewDeploy(t *testing.T) {
	for _, test := range []string{"allow", "create", "deny", "forged", "replace", "cancel", "maker"} {
		t.Run(test, func(t *testing.T) {
			e := newShell(t)
			out := standIn(t)
			spec := ownerChat
			if test == "maker" {
				spec = demoMaker
			}
			ch := e.startTurn(strings.TrimSuffix(spec, "}") + `,"reviewNetwork":true}`)
			turnID := next(t, ch, "turn").data["turn"]
			waitFile(t, filepath.Join(out, "ready"))
			var cfg struct {
				MCPServers map[string]struct{ URL string } `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(waitFile(t, filepath.Join(out, "mcp.json"))), &cfg); err != nil {
				t.Fatal(err)
			}
			cs := editClient(t, &mcp.StreamableClientTransport{Endpoint: cfg.MCPServers["webapps"].URL})
			finish := func() {
				if err := os.WriteFile(filepath.Join(out, "go"), []byte("Done\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			id, manifest := "notes", `{"id":"notes","name":"Notes"}`
			args := map[string]any{"name": "Notes"}
			if test != "create" {
				id = "demo"
				args = map[string]any{"app": id}
				var bad bool
				manifest, bad = call(t, cs, "read_app", map[string]any{"app": id, "path": "app.json"})
				if bad {
					t.Fatal("read before edit")
				}
			}
			before := e.s.installedFingerprint(id)
			args["files"] = []deployFile{
				{Path: "app.json", Text: strings.TrimSuffix(strings.TrimSpace(manifest), "}") + "," + reviewGrant + "}"},
				{Path: "index.html", Text: "<p>Updated</p>"},
			}
			result := make(chan *mcp.CallToolResult, 1)
			if test == "maker" {
				if _, bad := call(t, cs, "deploy_app", args); bad {
					t.Fatal("editor could not queue changes")
				}
				finish() // editor publishes only after the runtime exits
			} else {
				go func() {
					r, _ := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "deploy_app", Arguments: args})
					result <- r
				}()
			}
			req := next(t, ch, "call").data
			want := map[string]any{"app": id, "addresses": []any{map[string]any{"host": "api.example.test:8443", "method": "POST"}}}
			if req["name"] != reviewNetwork || !reflect.DeepEqual(req["arguments"], want) {
				t.Fatal("the review must display only app, host and method")
			}
			if e.s.installedFingerprint(id) != before {
				t.Fatal("published before approval")
			}
			state, answer := "allowed", "true"
			switch test {
			case "deny":
				state, answer = "denied", "false"
			case "forged":
				state, answer = "denied", `{"behavior":"allow","approved":true}`
			case "replace":
				replaceFromFile(t, e, id)
				before = e.s.installedFingerprint(id)
			case "cancel":
				state = "expired"
			}
			body := fmt.Sprintf(`{"id":%q,"result":%s}`, req["id"], answer)
			if res, _ := e.do("POST", "/shell/turns/answer", body, e.as("demo", nil)); res.StatusCode != 404 {
				t.Fatal("an app could grant network access")
			}
			path := "/shell/turns/answer"
			if test == "cancel" {
				path, body = "/shell/turns/stop", fmt.Sprintf(`{"turn":%q}`, turnID)
			}
			if res, _ := e.do("POST", path, body, nil); res.StatusCode != 204 {
				t.Fatalf("review reply: %d", res.StatusCode)
			}
			if got := next(t, ch, "call_end").data; !reflect.DeepEqual(got, map[string]any{"id": req["id"], "state": state}) {
				t.Fatal("unexpected decision receipt")
			}
			saved := test == "allow" || test == "create" || test == "maker"
			if test != "maker" && test != "cancel" {
				if r := <-result; r == nil || r.IsError == saved {
					t.Fatal("wrong deploy result")
				}
				finish()
			}
			done := next(t, ch, "done").data
			if !saved {
				if e.s.installedFingerprint(id) != before || done["savedApp"] != nil || done["revision"] != nil {
					t.Fatal("unapproved or stale change was saved")
				}
				return
			}
			app, ok := e.s.verifiedApp(id)
			if !ok || len(app.HTTPS) != 1 || app.HTTPS[0].URL != "https://api.example.test:8443/private-path?token=private-value" ||
				done["ok"] != true || test == "maker" && done["revision"] == nil || test != "maker" && done["savedApp"] != id {
				t.Fatal("missing approved change or receipt")
			}
		})
	}
}

func TestNetworkReviewScope(t *testing.T) {
	r := newRemote(t)
	if err := r.s.turns.validateTurnTools(&turnSpec{App: "shell", Functions: []funcSpec{{Name: reviewNetwork}}}); err == nil {
		t.Fatal("the review could be registered as a page tool")
	}
	if res, _ := r.do("POST", "/shell/turns", `{"app":"demo","runtime":"claude-code","prompt":"test","reviewNetwork":true}`, r.as("demo", nil)); res.StatusCode != 400 {
		t.Fatal("app requested owner network review")
	}
	id, address := r.addAssistant("Editor")
	cs := r.chat(address)
	_, _ = call(t, cs, "list_apps", nil)
	body := fmt.Sprintf(`{"version":1,"code":%q,"create":true}`, r.s.remote.assistantCode(id))
	if res, _ := r.do("POST", "/shell/remote/assistants/"+id+"/approve", body, nil); res.StatusCode != 204 {
		t.Fatal("could not approve remote editor")
	}
	files := []deployFile{{Path: "index.html", Text: "Notes"}, {Path: "app.json", Text: `{"id":"notes","name":"Notes",` + reviewGrant + "}"}}
	if _, bad := call(t, cs, "deploy_app", map[string]any{"name": "Notes", "files": files}); !bad || r.exists("apps", "notes") {
		t.Fatal("remote editor expanded network access")
	}
	for _, extra := range []string{`"localTools":true`, `"graph":{"clients":{"api":{"kind":"http","base_url":"https://api.example.test"}}}`} {
		var after AppInfo
		if err := json.Unmarshal([]byte("{"+extra+","+reviewGrant+"}"), &after); err != nil {
			t.Fatal(err)
		}
		if change, err := networkReview(AppInfo{}, after); err == nil || change != nil {
			t.Fatal("network prompt could also approve tools or graph services")
		}
	}
	g := Grant{Name: "send", Method: "POST", URL: "https://api.example.test/submit"}
	for _, grants := range [][]Grant{
		{g, g},
		{{Name: "send", Method: "POST", URL: "https://user@api.example.test/submit"}},
		{{Name: "send", Method: "POST", URL: "https://api.\u202eexample.test/submit"}},
		{{Name: "send", Method: "POST", URL: "https://api.example.test\u200b.other/submit"}},
		{{Name: "send", Method: "POST", URL: "http://api.example.test/submit"}},
	} {
		if change, err := networkReview(AppInfo{}, AppInfo{HTTPS: grants}); err == nil || change != nil {
			t.Fatal("ambiguous or unsafe address could be approved")
		}
	}
}

// Simulate changes between staging and the approved retry. The person sees
// only the host, but an approval must cover the original path and query too.
func TestNetworkReviewBoundToCandidate(t *testing.T) {
	e := newShell(t)
	tr := &turn{ID: "review", spec: turnSpec{App: "shell", ReviewNetwork: true}}
	e.s.turns.byID[tr.ID] = tr
	stopped := make(chan struct{})
	editor := appEditor{local: &turnEdits{turn: tr, cancelled: stopped, review: func(*networkChange) bool { return true }}}
	manifest := `{"id":"notes","name":"Notes",` + reviewGrant + "}"
	save := func(body string) error {
		files := []deployFile{{Path: "index.html", Text: "Notes"}, {Path: "app.json", Text: body}}
		_, _, err := e.s.deploy(editor, "Notes", true, files, nil, "test")
		return err
	}
	if err := save(manifest); !errors.As(err, &editor.approved) {
		t.Fatal("missing network review")
	}
	for _, value := range []string{"private-path", "private-value", "POST"} {
		if err := save(strings.Replace(manifest, value, "GET", 1)); !errors.Is(err, errNewReach) {
			t.Fatal("an approval followed a changed manifest")
		}
	}
	close(stopped)
	if err := save(manifest); err == nil || e.exists("apps", "notes") {
		t.Fatal("a stopped editor could still publish an approval")
	}
}
