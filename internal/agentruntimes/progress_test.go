package agentruntimes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestOwnerProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script to stand in for the runtime")
	}
	long := strings.Repeat("one long line ", 50)
	for _, tc := range []struct{ runtime, stream, want string }{
		{"claude-code", `{"type":"system","subtype":"init","session_id":"sample","model":"claude","tools":["PRIVATE"],"auth":"PRIVATE","mcp_servers":[{"url":"PRIVATE"}]}
{"type":"assistant","message":{"id":"a","content":[{"type":"thinking","thinking":"PRIVATE"},{"type":"text","text":"` + long + `\nsecond line"},{"type":"text","text":"One more"},{"type":"tool_use","id":"r","name":"mcp__webapps__read_app","input":{"app":"demo","path":"index.html","other":"PRIVATE"}}]}}
{"type":"tool_progress","tool_use_id":"r","tool_name":"read_app","elapsed_time_seconds":2}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"r","content":[{"type":"text","text":"<p>demo</p>"},{"type":"image","data":"PRIVATE"}]}]}}
{"type":"system","subtype":"task_notification","summary":"Made the app","output_file":"PRIVATE"}
{"type":"assistant","message":{"content":[{"type":"text","text":"Done"}]}}
{"type":"result","subtype":"success","result":"Done","duration_ms":80,"total_cost_usd":0.2,"usage":{"input_tokens":14,"output_tokens":6,"cache_read_input_tokens":5,"env":"PRIVATE"}}`,
			"status message message tool tool tool status message"},
		{"codex", `{"type":"thread.started","thread_id":"sample"}
{"type":"item.completed","item":{"type":"agent_message","text":"` + long + `\nsecond line"}}
{"type":"item.completed","item":{"type":"reasoning","text":"PRIVATE"}}
{"type":"item.started","item":{"id":"c","type":"command_execution","command":"go test ./..."}}
{"type":"item.completed","item":{"id":"c","type":"command_execution","command":"go test ./...","aggregated_output":"PRIVATE","exit_code":1,"status":"failed"}}
{"type":"item.updated","item":{"type":"todo_list","items":[{"text":"Write","completed":true,"internal":"PRIVATE"}]}}
{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"index.html","kind":"update","diff":"PRIVATE"}]}}
{"type":"item.completed","item":{"id":"m","type":"mcp_tool_call","server":"webapps","tool":"deploy_app","arguments":{"files":[{"path":"index.html","text":"<p>demo</p>"}]},"result":{"content":[{"type":"text","text":"Saved"}],"structured_content":"PRIVATE"}}}
{"type":"item.completed","item":{"type":"agent_message","text":"Done"}}
{"type":"turn.completed","usage":{"input_tokens":14,"cached_input_tokens":2,"output_tokens":6,"reasoning_output_tokens":3,"internal":"PRIVATE"}}`,
			"status message tool tool plan tool tool message"},
	} {
		t.Run(tc.runtime, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			rt, _ := ForTurn(tc.runtime)
			script := "#!/bin/sh\necho PRIVATE >&2\n/bin/cat <<'JSON'\n" + tc.stream + "\nJSON\n"
			if err := os.WriteFile(filepath.Join(dir, rt.Program), []byte(script), 0700); err != nil { //nolint:gosec // executable test runtime
				t.Fatal(err)
			}
			var events []fields
			var kinds, activity []string
			var session string
			h := Headless{Runtime: tc.runtime, Dir: dir, Own: true,
				OnSession:  func(s string) { session = s },
				OnActivity: func(s string) { activity = append(activity, s) },
				OnProgress: func(v fields) { events = append(events, v); kinds = append(kinds, str(v, "kind")) }}
			r := h.Run(t.Context())
			if !r.OK || r.Text != "Done" || session != "sample" || len(activity) != 0 || strings.Join(kinds, " ") != tc.want {
				t.Fatalf("%+v %s %v %v", r, session, kinds, activity)
			}
			if events[1]["text"] != long+"\nsecond line" {
				t.Error("lost dialogue")
			}
			checkProgress(t, events)
			h.Own = false
			events = nil
			if r = h.Run(t.Context()); !r.OK || len(events) != 0 || !slices.Contains(activity, "Done") {
				t.Fatalf("app progress: %+v %v", r, activity)
			}
			h.DataOnly = true
			kinds, activity = nil, nil
			if r = h.Run(t.Context()); !r.OK || strings.Join(kinds, " ") != tc.want || len(activity) != 0 {
				t.Fatalf("private action conversation: %+v %v", r, kinds)
			}
			checkProgress(t, events)
		})
	}
}

func checkProgress(t *testing.T, events []fields) {
	t.Helper()
	wire, err := json.Marshal(events)
	if err != nil || strings.Contains(string(wire), "PRIVATE") {
		t.Fatal("private runtime data in owner events")
	}
	for _, e := range events {
		d := object(e["details"])
		switch e["name"] {
		case "init":
			if d["model"] != "claude" {
				t.Error("missing model")
			}
		case "command_execution":
			if e["state"] == "started" && d["command"] != "go test ./..." || e["state"] == "failed" && d["exit_code"] != float64(1) {
				t.Error("missing command or exit code")
			}
		case "read_app":
			if e["state"] == "completed" && d["output"] != "<p>demo</p>" {
				t.Error("missing tool result")
			}
		case "deploy_app":
			if d["output"] != "Saved" || d["files"] == nil {
				t.Error("missing deploy")
			}
		}
	}
}

func TestProgressKeepsPrivateDataOut(t *testing.T) {
	var events []fields
	p := reporter{tools: make(map[string]string), emit: func(v fields) { events = append(events, v) }, endpoint: "http://127.0.0.1/mcp/turn/PRIVATE"}
	p.read("claude-code", fields{"type": "assistant", "message": fields{"content": []any{
		fields{"type": "tool_use", "name": "mcp__webapps__permission", "id": "p", "input": fields{"input": "PRIVATE"}},
		fields{"type": "tool_use", "name": "Bash", "id": "cmd", "input": fields{"command": "export A=PRIVATE"}},
		fields{"type": "text", "text": "See " + p.endpoint},
	}}})
	p.read("claude-code", fields{"type": "user", "message": fields{"content": []any{
		fields{"type": "tool_result", "tool_use_id": "p", "content": "PRIVATE"},
	}}})
	p.read("codex", fields{"type": "item.completed", "item": fields{"type": "mcp_tool_call", "id": "other", "server": "external", "tool": "read_app", "arguments": fields{"path": "PRIVATE"}, "result": fields{"content": "PRIVATE"}}})
	p.read("codex", fields{"type": "turn.failed", "error": fields{"message": "PRIVATE"}})
	p.read("claude-code", fields{"type": "result", "subtype": "error", "result": "PRIVATE"})
	if len(events) != 7 || events[5]["kind"] != "error" || events[6]["state"] != "failed" {
		t.Fatal("lost public status")
	}
	checkProgress(t, events)
}

func TestProgressBudget(t *testing.T) {
	var events []fields
	p := reporter{tools: make(map[string]string), emit: func(v fields) { events = append(events, v) }}
	for seconds := range 21 {
		p.read("claude-code", fields{"type": "tool_progress", "tool_use_id": "cmd", "elapsed_time_seconds": float64(seconds)})
	}
	if len(events) != 3 {
		t.Fatalf("%d heartbeats", len(events))
	}
	large := strings.Repeat("a", maxToolText+1)
	p.read("codex", fields{"type": "item.completed", "item": fields{"id": "r", "type": "mcp_tool_call", "server": "webapps", "tool": "read_app", "result": fields{"content": large}}})
	if d := object(events[3]["details"]); d["private_output"] != true || d["output_bytes"] != len(large) || d["output"] != nil {
		t.Fatal("oversize tool output escaped")
	}
	p.toolBytes = 1 << 20
	p.send("tool", "assistant", "cmd", "started", "Bash", "", fields{"command": "ls"})
	p.send("message", "assistant", "", "completed", "", large, nil)
	if object(events[4]["details"])["private_details"] != true || events[5]["text"] != large {
		t.Fatal("tool output displaced the conversation")
	}
}

func TestProgressPublicDetails(t *testing.T) {
	var events []fields
	p := reporter{tools: make(map[string]string), emit: func(v fields) { events = append(events, v) }}
	for _, line := range []string{
		`{"type":"system","subtype":"api_retry","error":"rate_limit","error_status":429,"attempt":2,"max_retries":3,"retry_delay_ms":100,"diagnostic":"PRIVATE"}`,
		`{"type":"tool_use_summary","summary":"Updated the clock.","raw":"PRIVATE"}`,
		`{"type":"system","subtype":"task_progress","description":"Checking the app.","last_tool_name":"mcp__PRIVATE__billing","usage":{"duration_ms":64,"total_tokens":80,"tool_uses":3}}`,
		`{"type":"result","subtype":"success","permission_denials":[{"input":"PRIVATE"}],"usage":{"cache_creation_input_tokens":2,"server_tool_use":{"web_search_requests":1}},"modelUsage":{"sample":{"inputTokens":19,"extra":"PRIVATE"}}}`,
	} {
		var event fields
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		p.read("claude-code", event)
	}
	p.read("codex", fields{"type": "error", "message": "Reconnecting... 1/5"})
	p.read("codex", fields{"type": "turn.failed", "error": fields{"message": "Rate limit exceeded. Raw diagnostic PRIVATE"}})
	if len(events) != 6 {
		t.Fatalf("missing status or summary, got %d events", len(events))
	}
	checkProgress(t, events)
	if d := object(events[0]["details"]); d["error_status"] != float64(429) || d["retry_delay_ms"] != float64(100) || d["status"] != "rate_limit" {
		t.Fatal("missing retry metadata")
	}
	if events[1]["text"] != "Updated the clock." || events[2]["text"] != "Checking the app." {
		t.Fatal("missing progress text")
	}
	if d := object(events[2]["details"]); len(d) != 3 || d["duration_ms"] != float64(64) || d["tool_uses"] != float64(3) || d["tool"] != "mcp_tool_call" {
		t.Fatal("unexpected task details")
	}
	if d := object(events[3]["details"]); len(d) != 1 || d["permission_denials"] != 1 || events[3]["kind"] != "status" {
		t.Fatal("missing permission warning or unexpected provider information")
	}
	if events[4]["state"] != "updated" || events[5]["state"] != "failed" || events[5]["text"] != "Rate limit exceeded" {
		t.Fatal("retry or failure lost")
	}
}

func TestProgressSkipsProviderUsage(t *testing.T) {
	p := reporter{emit: func(v fields) {
		t.Errorf("unexpected event %q from provider accounting", v["event"])
	}}
	for _, tc := range []struct{ runtime, line string }{
		{"claude-code", `{"type":"rate_limit_event","rate_limit_info":{"status":"warning","rateLimitType":"weekly","utilization":0.8,"resetsAt":99}}`},
		{"claude-code", `{"type":"result","subtype":"success","duration_ms":40,"total_cost_usd":1.2,"modelUsage":{"sample":{"costUSD":1.2}},"usage":{"input_tokens":31,"output_tokens":9}}`},
		{"codex", `{"type":"turn.completed","usage":{"input_tokens":33,"cached_input_tokens":10,"output_tokens":1,"reasoning_output_tokens":4}}`},
		{"codex", `{"type":"account.rateLimits.updated","rateLimits":{"primary":{"usedPercent":80}}}`},
	} {
		var ev fields
		if err := json.Unmarshal([]byte(tc.line), &ev); err != nil {
			t.Fatal(err)
		}
		p.read(tc.runtime, ev)
	}
}

func TestProgressCommandPrivacy(t *testing.T) {
	for i, command := range []string{"curl -u me:PRIVATE", "command --TOKEN PRIVATE", "tool --oauth2-bearer PRIVATE", "cmd -H 'X-Session: PRIVATE'", "git clone ssh://me:PRIVATE@host", "FOO=PRIVATE cmd", "cmd --passphrase PRIVATE"} {
		d := fields{}
		detail(d, "command", command)
		if d["command"] != nil || d["private_command"] != true {
			t.Errorf("command credentials exposed in fixture %d", i)
		}
	}
	d := fields{}
	detail(d, "text", `<svg xmlns="http://www.w3.org/2000/svg" id="clock"/>`)
	if d["text"] == nil {
		t.Error("ordinary HTML suppressed")
	}
	p := reporter{tools: make(map[string]string)}
	p.start("a", "mcp__webapps__read_app", fields{"path": "config/access-tokens.json"}, d)
	p.finish("a", "PRIVATE", d)
	if d["output"] != nil || d["private_output"] != true {
		t.Error("private file contents exposed")
	}
	p.emit = func(v fields) { checkProgress(t, []fields{v}) }
	p.start("a", "mcp__webapps__read_app", fields{"path": "index.html"}, fields{})
	p.read("codex", fields{"type": "item.completed", "item": fields{"type": "mcp_tool_call", "id": "a", "server": "external", "tool": "read_app", "result": fields{"content": "PRIVATE"}}})
}

func TestProgressCompletion(t *testing.T) {
	var dialogue []string
	h := Headless{Runtime: "claude-code", Own: true, OnProgress: func(v fields) {
		if v["kind"] == "message" {
			dialogue = append(dialogue, str(v, "text"))
		}
	}}
	p := reporter{tools: make(map[string]string), emit: h.OnProgress}
	var end Result
	var last string
	for _, ev := range []fields{
		{"type": "assistant", "message": fields{"id": "m", "content": []any{fields{"type": "text", "text": "One"}, fields{"type": "text", "text": "Two"}}}},
		{"type": "result", "result": "One\n\nTwo", "subtype": "success"},
	} {
		p.read(h.Runtime, ev)
		h.readEvent(ev, &end, &last)
	}
	if !slices.Equal(dialogue, []string{"One", "Two"}) || last != "Two" || !end.OK || end.Text != "One\n\nTwo" {
		t.Fatalf("dialogue %v, result %+v", dialogue, end)
	}
}

func TestCodexReconnect(t *testing.T) {
	for name, h := range map[string]Headless{
		"owner":    {Own: true, OnProgress: func(fields) {}},
		"work":     {OnActivity: func(string) {}},
		"choice":   {DataOnly: true},
		"question": {DataOnly: true, OnActivity: func(string) {}},
	} {
		t.Run(name, func(t *testing.T) {
			h.Runtime = "codex"
			var end Result
			last := "Done"
			h.readEvent(fields{"type": "error", "message": "Reconnecting... 2/5"}, &end, &last)
			h.readEvent(fields{"type": "turn.completed"}, &end, &last)
			if !end.OK || end.Err != "" || end.Text != last {
				t.Fatal("a retry turned a successful completion into a failure")
			}
			h.readEvent(fields{"type": "turn.failed", "message": "Reconnecting... 2/5"}, &end, &last)
			if end.Err == "" {
				t.Fatal("a terminal failure was mistaken for a retry")
			}
		})
	}
}

func TestProgressCapsStructuredDetails(t *testing.T) {
	large := strings.Repeat("<", maxToolText+1)
	var events []fields
	p := reporter{emit: func(v fields) { events = append(events, v) }}
	size := maxDetailRows + 1
	for _, item := range []fields{
		{"type": "todo_list", "items": []any{fields{"text": large}}},
		{"type": "todo_list", "items": make([]any, size)},
		{"type": "file_change", "changes": make([]any, size)},
		{"type": "collab_tool_call", "receiver_thread_ids": make([]any, size)},
	} {
		p.read("codex", fields{"type": "item.completed", "item": item})
	}
	if len(events) != 4 {
		t.Fatal("lost progress marker")
	}
	for _, ev := range events {
		wire, err := json.Marshal(ev)
		if err != nil || len(wire) > 300 || object(ev["details"])["private_details"] != true {
			t.Fatal("unbounded structured data")
		}
	}
}

func TestCodexErrorItemsAreNotTurnFailures(t *testing.T) {
	for _, tc := range []struct{ notice, name string }{
		{"Model metadata for PRIVATE not found. Defaulting to fallback metadata. This can cause PRIVATE", "model_metadata_fallback"},
		{"PRIVATE", "warning"},
	} {
		var events []fields
		h := Headless{Runtime: "codex", Own: true, OnProgress: func(v fields) { events = append(events, v) }}
		p := reporter{emit: h.OnProgress}
		var end Result
		var last string
		for _, ev := range []fields{
			{"type": "thread.started"},
			{"type": "item.completed", "item": fields{"type": "error", "id": "notice", "message": tc.notice}},
			{"type": "turn.started"},
			{"type": "item.completed", "item": fields{"type": "agent_message", "text": "Done"}},
			{"type": "turn.completed"},
		} {
			p.read(h.Runtime, ev)
			h.readEvent(ev, &end, &last)
		}
		checkProgress(t, events)
		if !end.OK || end.Err != "" || end.Text != "Done" || len(events) != 4 || events[1]["kind"] != "status" || events[1]["name"] != tc.name || events[1]["state"] == "failed" {
			t.Error("nonfatal notice marked the turn as failed")
		}
	}
}
