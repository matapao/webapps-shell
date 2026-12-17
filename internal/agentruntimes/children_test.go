package agentruntimes

import (
	"encoding/json"
	"testing"
)

func childFixture(t *testing.T, runtime string) func(string, int, bool) {
	t.Helper()
	var events []fields
	p := reporter{tools: make(map[string]string), emit: func(v fields) { events = append(events, v) }}
	return func(line string, count int, agent bool) {
		t.Helper()
		var ev fields
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		events = nil
		p.read(runtime, ev)
		if len(events) != 1 {
			t.Fatalf("got %d events, expected one", len(events))
		}
		checkProgress(t, events)
		got, ok := events[0]["activeAgents"].(int)
		if ok != (count >= 0) || (ok && got != count) {
			t.Fatalf("active agents = %v, want %d (-1 means unknown)", events[0]["activeAgents"], count)
		}
		if (object(events[0]["details"])["agent"] == true) != agent {
			t.Fatal("incorrect agent classification")
		}
	}
}

func TestCodexChildStates(t *testing.T) {
	read := childFixture(t, "codex")
	read(`{"type":"thread.started","thread_id":"parent"}`, -1, false)
	read(`{"type":"item.started","item":{"type":"collab_tool_call","tool":"spawn_agent","status":"in_progress"}}`, -1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"spawn_agent","status":"completed","receiver_thread_ids":["a"],"agents_states":{"a":{"status":"pending_init"}}}}`, -1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"spawn_agent","status":"failed","receiver_thread_ids":["a"]}}`, -1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"spawn_agent","status":"completed","prompt":"PRIVATE","receiver_thread_ids":["a"],"agents_states":{"a":{"status":"running","message":"PRIVATE"}}}}`, 1, true)
	read(`{"type":"item.started","item":{"type":"collab_tool_call","tool":"wait","receiver_thread_ids":["a","b","parent"],"agents_states":{"parent":{"status":"running"},"a":{"status":"running"},"b":{"status":"running"}}}}`, 2, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"wait","status":"completed","agents_states":{"a":{"status":"completed","message":"PRIVATE"}}}}`, 1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"close_agent","status":"failed","receiver_thread_ids":["b"]}}`, 1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"close_agent","status":"completed","receiver_thread_ids":["b"],"agents_states":{"b":{"status":"running"}}}}`, 0, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"resume_agent","status":"completed","agents_states":{"a":{"status":"running"}}}}`, 1, true)
	read(`{"type":"item.completed","item":{"type":"collab_tool_call","tool":"wait","status":"completed","agents_states":{"a":{"status":"errored"}}}}`, 0, true)
	read(`{"type":"item.updated","item":{"type":"collab_tool_call","tool":"wait","agents_states":{"c":{"status":"running"}}}}`, 1, true)
	read(`{"type":"turn.failed","error":{"message":"PRIVATE"}}`, 0, false)
}

func TestClaudeChildStates(t *testing.T) {
	read := childFixture(t, "claude-code")
	read(`{"type":"system","subtype":"task_started","task_id":"shell","task_type":"local_bash"}`, -1, false)
	read(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Agent","id":"a","input":{"prompt":"PRIVATE"}}]}}`, -1, false)
	read(`{"type":"system","subtype":"task_started","tool_use_id":"a","task_id":"t","task_type":"local_agent"}`, 1, true)
	read(`{"type":"system","subtype":"task_progress","task_id":"t"}`, 1, true)
	read(`{"type":"assistant","parent_tool_use_id":"a","message":{"content":[{"type":"text","text":"Working."}]}}`, 1, true)
	read(`{"type":"user","tool_use_result":{"status":"async_launched","agentId":"async","prompt":"PRIVATE"},"message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"PRIVATE"}]}}`, 1, true)
	read(`{"type":"system","subtype":"task_started","task_type":"local_agent","task_id":"b"}`, 2, true)
	read(`{"type":"system","subtype":"task_notification","status":"failed","task_id":"t"}`, 1, true)
	read(`{"type":"system","subtype":"task_notification","status":"completed","task_id":"shell"}`, 1, false)
	read(`{"type":"system","subtype":"task_notification","status":"stopped","task_id":"b"}`, 0, true)
	read(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Task","id":"c"}]}}`, 0, false)
	read(`{"type":"assistant","parent_tool_use_id":"c","message":{"content":[{"type":"text","text":"Working."}]}}`, 1, true)
	read(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","is_error":true}]}}`, 0, true)
	read(`{"type":"system","subtype":"task_started","task_type":"remote_agent","task_id":"other"}`, 1, true)
	read(`{"type":"result","subtype":"success","permission_denials":[{"input":"PRIVATE"}]}`, 0, false)
}
