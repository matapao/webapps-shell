package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestQuestionPermissionAnswer(t *testing.T) {
	options := []any{map[string]any{"label": "Red"}, map[string]any{"label": "Blue"}}
	const first = "Colors?"
	const second = "Use https://example.invalid/private?"
	questions := []any{
		map[string]any{"question": first, "options": options, "multiSelect": true},
		map[string]any{"question": second, "options": options},
	}
	input := map[string]any{"questions": questions}
	args := map[string]any{"tool_name": "AskUserQuestion", "input": input}
	shown := "Use https://example.invalid/…"
	replies := map[string]any{first: "Red, Blue", shown: "A custom answer"}
	answer := map[string]any{"behavior": "allow", "answers": replies, "updatedInput": map[string]any{"questions": "changed"}}
	got := permissionAnswer(args, answer)
	want := map[string]any{"questions": questions, "answers": map[string]string{first: "Red, Blue", second: "A custom answer"}}
	if got["behavior"] != "allow" || !reflect.DeepEqual(got["updatedInput"], want) || input["answers"] != nil {
		t.Fatal("answers were not bound to the original questions")
	}
	for _, bad := range []map[string]any{
		nil, {"behavior": "deny", "answers": replies}, {"behavior": "allow", "updatedInput": want},
		{"behavior": "allow", "answers": map[string]any{first: "Red"}},
		{"behavior": "allow", "answers": map[string]any{first: "Red", "other": "Blue"}},
		{"behavior": "allow", "answers": map[string]any{first: "Red", shown: true}},
		{"behavior": "allow", "answers": map[string]any{first: " ", shown: "Blue"}},
	} {
		if r := permissionAnswer(args, bad); r["behavior"] != "deny" || r["updatedInput"] != nil {
			t.Fatal("malformed or declined answer accepted")
		}
	}
	for _, bad := range []any{nil, "wrong", []any{nil, nil}, []any{questions[0], questions[0]},
		[]any{questions[1], map[string]any{"question": "Use https://example.invalid/other?", "options": options}}} {
		input["questions"] = bad
		if permissionAnswer(args, answer)["behavior"] != "deny" {
			t.Fatal("ambiguous or malformed questions accepted")
		}
	}
	command := map[string]any{"command": "original"}
	got = permissionAnswer(map[string]any{"tool_name": "Bash", "input": command}, answer)
	if got["behavior"] != "allow" || !reflect.DeepEqual(got["updatedInput"], command) {
		t.Fatal("answers changed an ordinary tool's input")
	}
}

func TestQuestionValidation(t *testing.T) {
	if !validQuestion(map[string]any{"question": "What should change?"}) {
		t.Fatal("open question rejected")
	}
	for _, bad := range []map[string]any{
		{}, {"question": " "}, {"question": strings.Repeat("ø", maxQuestion+1)},
		{"question": "Why?", "multiple": "yes"}, {"question": "Why?", "payload": true},
		{"question": "Why?", "options": nil}, {"question": "Why?", "options": []any{1}},
		{"question": "Why?", "options": []any{"one", "one"}}, {"question": "Why?", "options": make([]any, 13)},
	} {
		if validQuestion(bad) {
			t.Fatal("invalid question accepted")
		}
	}
	for _, answer := range []funcAnswer{{Error: "private"}, {Result: "  "}, {Result: strings.Repeat("x", maxAnswer+1)}, {Result: map[string]any{"behavior": "allow"}}} {
		if r := questionResult(answer); !r.IsError || strings.Contains(textOf(r), "private") {
			t.Fatal("declined or malformed answer returned to agent")
		}
	}
}

func TestQuestionTurn(t *testing.T) {
	out := standIn(t)
	e := newShell(t)
	ch := e.startTurn(ownerChat)
	if next(t, ch, "turn").data["callReceipts"] != true {
		t.Fatal("missing owner call receipt capability")
	}
	waitFile(t, filepath.Join(out, "ready"))
	var cfg struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(waitFile(t, filepath.Join(out, "mcp.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	cs := editClient(t, &mcp.StreamableClientTransport{Endpoint: cfg.MCPServers["webapps"].URL})
	result := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, _ := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "ask_user", Arguments: map[string]any{
			"question": "Colors? token=private", "options": []string{"Red", "Blue"}, "multiple": true,
		}})
		result <- r
	}()
	data := next(t, ch, "call").data
	args, _ := data["arguments"].(map[string]any)
	if data["name"] != "ask_user" || args["question"] != "Colors? [redacted]" || args["multiple"] != true ||
		!reflect.DeepEqual(args["options"], []any{"Red", "Blue"}) {
		t.Fatal("question was lost or its confidential input was shown")
	}
	body := fmt.Sprintf(`{"id":%q,"result":"Another color"}`, data["id"])
	if res, _ := e.do("POST", "/shell/turns/answer", body, e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatal("an app could answer the owner's question")
	}
	if res, _ := e.do("POST", "/shell/turns/answer", body, nil); res.StatusCode != 204 {
		t.Fatal("answer failed")
	}
	if r := <-result; r == nil || r.IsError || textOf(r) != "Another color" {
		t.Fatal("free text answer did not reach the caller")
	}
	if !reflect.DeepEqual(next(t, ch, "call_end").data, map[string]any{"id": data["id"], "state": "answered"}) {
		t.Fatal("incorrect answer receipt")
	}
	if res, _ := e.do("POST", "/shell/turns/answer", body, nil); res.StatusCode != 404 {
		t.Fatal("a question was answered twice")
	}
	if err := os.WriteFile(filepath.Join(out, "go"), []byte("Done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if next(t, ch, "done").data["ok"] != true {
		t.Fatal("question turn failed")
	}
}

func TestQuestionCallReceipts(t *testing.T) {
	native := map[string]any{"tool_name": "AskUserQuestion", "input": map[string]any{"questions": []any{
		map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}}},
	}}}
	bash := map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "pwd"}}
	allow := funcAnswer{Result: map[string]any{"behavior": "allow", "updatedInput": "ignored"}}
	answered := funcAnswer{Result: map[string]any{"behavior": "allow", "answers": map[string]any{"Which?": "B"}}}
	for _, tc := range []struct {
		test, app, name string
		args            map[string]any
		reply           funcAnswer
		want            string
	}{
		{"legacy approval", "shell", "permission", bash, allow, "allowed"},
		{"denial", "shell", "permission", bash, funcAnswer{Result: map[string]any{"behavior": "deny"}}, "denied"},
		{"error wins", "shell", "permission", bash, funcAnswer{Error: "private", Result: allow.Result}, "denied"},
		{"native", "shell", "permission", native, answered, "answered"},
		{"missing native answer", "shell", "permission", native, allow, "skipped"},
		{"invalid answer", "shell", askUserTool, nil, allow, "skipped"},
		{"cancel", "shell", askUserTool, nil, funcAnswer{}, "expired"},
		{"timeout", "shell", "permission", bash, funcAnswer{}, "expired"},
		{"page function", "shell", "show_apps", nil, allow, ""},
		{"app function", "demo", "permission", bash, allow, ""},
	} {
		t.Run(tc.test, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := progressTurn(t)
				tr.ID, tr.spec.App, tr.calls = "turn", tc.app, make(map[string]chan funcAnswer)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					(&turns{}).function(ctx, tr, tc.name, tc.args, "")
					close(done)
				}()
				synctest.Wait()
				tr.mu.Lock()
				call := tr.calls["turn-c1"]
				pending := len(tr.events) == 1 && tr.events[0].Name == "call"
				tr.mu.Unlock()
				if !pending || call == nil {
					t.Fatal("missing pending call")
				}
				switch tc.test {
				case "cancel":
					cancel()
				case "timeout": // Let the virtual clock advance.
				default:
					call <- tc.reply
				}
				<-done
				if len(tr.calls) != 0 || tc.want == "" && len(tr.events) != 1 {
					t.Fatal("call leaked or unexpected receipt")
				}
				if tc.want != "" {
					var receipt map[string]any
					if len(tr.events) != 2 || tr.events[1].Name != "call_end" || json.Unmarshal(tr.events[1].Data, &receipt) != nil ||
						!reflect.DeepEqual(receipt, map[string]any{"id": "turn-c1", "state": tc.want}) {
						t.Fatal("expected one receipt with only the call id and validated state")
					}
				}
			})
		})
	}
}

func TestQuestionToolScope(t *testing.T) {
	e := newShell(t)
	hasQuestion := func(cs *mcp.ClientSession) bool {
		list, err := cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == "ask_user" })
	}
	maker, finish := e.editTurn(demoMaker)
	if !hasQuestion(maker) {
		t.Fatal("missing question tool in editor")
	}
	finish("Done")
	app, finish := e.editTurn(`{"app":"demo","runtime":"claude-code","prompt":"Test"}`)
	if hasQuestion(app) || hasQuestion(editClient(t, e.mcpTransport())) {
		t.Fatal("question tool escaped the owner's turn")
	}
	finish("Done")
}
