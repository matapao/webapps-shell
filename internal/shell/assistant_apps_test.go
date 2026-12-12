package shell

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An approved AI chat gets the tools of the apps the person lets it use, and
// their views; a read is answered at once, anything else waits for the
// person's OK in WebApps.
func TestAssistantApps(t *testing.T) {
	r := newRemote(t)
	installNotes(t, r.shellEnv)
	st := r.s.state("notes")
	_, rev, _ := st.read()
	if _, _, err := st.write([]byte(`{"notes":["milk"]}`), rev); err != nil {
		t.Fatal(err)
	}
	id, address := r.addAssistant("Claude")
	code := r.s.remote.assistantCode(id)
	cs := r.chat(address)
	if _, bad := call(t, cs, "list_apps", nil); !bad {
		t.Fatal("asked before approval")
	}
	if res, b := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"code":"`+code+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d %s", res.StatusCode, b)
	}
	has := func(name string) *mcp.Tool {
		tools, err := cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tl := range tools.Tools {
			if tl.Name == name {
				return tl
			}
		}
		return nil
	}
	if has("notes_list") != nil {
		t.Fatal("an app's tools before the person lets the chat use them")
	}
	if res, b := r.do("POST", "/shell/remote/assistants/"+id+"/apps", `{"apps":["notes","none"]}`, nil); res.StatusCode != 200 || !strings.Contains(b, `["notes"]`) {
		t.Fatalf("apps: %d %s", res.StatusCode, b)
	}
	add := has("notes_add_note")
	if has("notes_list") == nil || add == nil {
		t.Fatal("the app's tools aren't the chat's")
	}
	ui, _ := add.Meta["ui"].(map[string]any)
	uri, _ := ui["resourceUri"].(string)
	if uri != "ui://webapps/notes_add_note" {
		t.Fatalf("view: %v", add.Meta)
	}
	res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil || len(res.Contents) != 1 || res.Contents[0].MIMEType != uiMIME || res.Contents[0].Text != "<p>Added</p>" {
		t.Fatalf("the view: %v %+v", err, res)
	}

	if text, bad := call(t, cs, "notes_list", nil); bad || text != `["milk"]` {
		t.Fatalf("read: %v %s", bad, text)
	}
	chatWaits = 0 // told at once that it waits, not after a chat's wait
	t.Cleanup(func() { chatWaits = defaultChatWaits })
	if text, bad := call(t, cs, "notes_add_note", map[string]any{"text": "eggs"}); bad || !strings.Contains(text, "waits for the person's OK") {
		t.Fatalf("held: %v %s", bad, text)
	}
	if n := r.s.srv.Waiting()[""]; n != 1 {
		t.Fatalf("waiting for the person: %v", r.s.srv.Waiting())
	}

	// Taken away: the tools go.
	if res, _ := r.do("POST", "/shell/remote/assistants/"+id+"/apps", `{"apps":[]}`, nil); res.StatusCode != 200 {
		t.Fatalf("apps: %d", res.StatusCode)
	}
	if has("notes_add_note") != nil {
		t.Fatal("still the chat's")
	}
}
