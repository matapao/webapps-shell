package agentruntimes

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
)

// reporter belongs to one owner turn. Build new display records, never expose
// a runtime event, diagnostics, private reasoning or arbitrary tool data.
// The shell applies its normal credential redaction before retaining them.
type reporter struct {
	emit      func(map[string]any)
	children  children
	tools     map[string]string
	endpoint  string
	toolBytes int
	lastTool  string
	lastTick  int
}

type fields = map[string]any

func object(v any) fields           { m, _ := v.(fields); return m }
func array(v any) []any             { a, _ := v.([]any); return a }
func str(m fields, k string) string { s, _ := m[k].(string); return s }

// Tool names from personal MCP servers may include a host or account.
func toolName(name string) string {
	if strings.HasPrefix(name, "mcp__") && !strings.HasPrefix(name, "mcp__webapps__") {
		return "mcp_tool_call"
	}
	return strings.TrimPrefix(name, "mcp__webapps__")
}

func (p *reporter) send(kind, event, id, state, name, text string, d fields) {
	m := fields{"kind": kind, "event": event, "state": state}
	if p.children.running != nil {
		if event == "turn.failed" || event == "result" {
			clear(p.children.running)
		}
		m["activeAgents"] = len(p.children.running)
	}
	if displayID(id) {
		m["id"] = id
	}
	if displayID(name) {
		m["name"] = name
	}
	if text != "" {
		if p.endpoint != "" {
			text = strings.ReplaceAll(text, p.endpoint, "[redacted]")
		}
		if kind == "message" || kind == "error" || !privateData.MatchString(text) {
			m["text"] = text
		} else {
			if d == nil {
				d = fields{}
			}
			d["private_text"], d["text_bytes"] = true, len(text)
		}
	}
	// Reserve room in the turn's replay budget for dialogue and questions.
	if (kind == "tool" || kind == "plan") && len(d) > 0 {
		b, err := json.Marshal(d)
		if err != nil || len(b) > maxToolText || p.toolBytes+len(b) > 1<<20 {
			d = fields{"private_details": true, "details_bytes": len(b)}
		} else {
			p.toolBytes += len(b)
		}
	}
	if len(d) > 0 {
		m["details"] = d
	}
	p.emit(m)
}

func numbers(d, src fields, keys ...string) {
	for _, k := range keys {
		if v, ok := src[k].(float64); ok {
			d[k] = v
		}
	}
}

// Native commands and arbitrary tool results may contain credentials. Only
// show ordinary commands and the known, small WebApps edit payloads.
var privateData = regexp.MustCompile(`(?i)(?:/mcp/|\.env\b|private.?key|bearer\s|authorization|api.?key|password|passwd|secret|credential|cookie|access.?token|token["']?\s*[:=]|://[^/\s]+@)`)
var privatePath = regexp.MustCompile(`(?i)(?:\.(?:pem|key|p12|pfx|netrc)|(?:^|[/\\])id_(?:rsa|ecdsa|ed25519)|(?:^|[-_./\\])(?:tokens?|auth|login|sessions?)(?:\.(?:json|ya?ml|toml|txt|ini))?)$`)
var privateEnvironment = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*=|\$[\w{]`)

const (
	maxToolText   = 64 << 10
	maxDetailRows = 256
)

func detail(d fields, k, value string) {
	if value == "" {
		return
	}
	if len(value) > maxToolText || privateData.MatchString(value) ||
		k == "command" && (SensitiveCommand(value) || privateEnvironment.MatchString(value)) ||
		k == "path" && (len(value) > 4096 || privatePath.MatchString(value)) {
		d["private_"+k] = true
		d[k+"_bytes"] = len(value)
		return
	}
	d[k] = value
}

func (p *reporter) start(id, name string, in, d fields) {
	if displayID(id) {
		p.tools[id] = name
	}
	switch name {
	case "Bash", "command_execution":
		detail(d, "command", str(in, "command"))
	case "Read", "Write", "Edit", "MultiEdit":
		detail(d, "path", str(in, "file_path"))
		numbers(d, in, "offset", "limit")
	case "mcp__webapps__read_app", "mcp__webapps__deploy_app":
		for _, k := range []string{"app", "name", "path", "note"} {
			detail(d, k, str(in, k))
		}
		if d["private_path"] == true && displayID(id) {
			// Never display a private file's contents, even if the text
			// itself would be indistinguishable from ordinary prose.
			p.tools[id] = toolName(name)
		}
		if count := len(array(in["files"])) + len(array(in["remove"])); count > maxDetailRows {
			d["file_count"], d["private_details"] = count, true
			return
		}
		var files []any
		left := maxToolText
		for _, f := range array(in["files"]) {
			file := object(f)
			row := fields{}
			detail(row, "path", str(file, "path"))
			text := str(file, "text")
			left -= len(text)
			if left >= 0 && row["path"] != nil {
				detail(row, "text", text)
			} else {
				row["text_bytes"], row["private_text"] = len(text), true
			}
			files = append(files, row)
		}
		for _, f := range array(in["remove"]) {
			row := fields{"kind": "remove"}
			path, _ := f.(string)
			detail(row, "path", path)
			files = append(files, row)
		}
		if len(files) > 0 {
			d["files"] = files
		}
	}
}

func (p *reporter) finish(id string, content any, d fields) string {
	name := p.tools[id]
	delete(p.tools, id)
	text, _ := content.(string)
	size := len(text)
	var parts strings.Builder
	for _, c := range array(content) {
		if block := object(c); block["type"] == "text" {
			s := str(block, "text")
			size += len(s)
			if size <= maxToolText {
				parts.WriteString(s)
			}
		}
	}
	switch name {
	case "mcp__webapps__ask_user", "AskUserQuestion":
		// The owner sees their response in the question card, with its
		// own ordered receipt. Never duplicate the answer in telemetry.
		return toolName(name)
	case "mcp__webapps__read_app", "mcp__webapps__deploy_app", "mcp__webapps__install_app":
		if size <= maxToolText {
			detail(d, "output", text+parts.String())
			return toolName(name)
		}
	}
	if content != nil {
		d["private_output"], d["output_bytes"] = true, size
	}
	return toolName(name)
}

// A runtime error may contain authentication details, environment values or
// a server response. Keep only recognized public phrases and status codes.
var publicError = regexp.MustCompile(`(?i)\b(?:rate limit(?: exceeded| reached)?|usage limit|not logged in|authentication failed|invalid api key|insufficient credits|context window exceeded|context length exceeded|prompt is too long|request timed out|connection timed out|connection refused|network error|permission denied|server overloaded|service unavailable|stream disconnected|model not found)\b`)
var reconnect = regexp.MustCompile(`^Reconnecting(?:\.\.\.|…) [0-9]{1,4}/[0-9]{1,4}$`)

func failure(ev fields, d fields) string {
	e := object(ev["error"])
	numbers(d, e, "status", "status_code", "retry_after_ms")
	switch code := cmp.Or(str(ev, "error"), str(e, "code"), str(e, "type")); code {
	case "authentication_failed", "authentication_error", "billing_error", "rate_limit", "rate_limit_error", "overloaded_error", "invalid_request_error", "context_window_exceeded", "usage_limit_exceeded", "server_error", "api_error", "max_output_tokens":
		d["status"] = code
	}
	return publicError.FindString(cmp.Or(str(e, "message"), str(ev, "message"), str(ev, "result")))
}

func (p *reporter) read(runtime string, ev fields) {
	event := str(ev, "type")
	if runtime == "codex" {
		p.codex(event, ev)
		return
	}
	id := str(ev, "tool_use_id")
	d := fields{}
	switch event {
	case "system":
		name := str(ev, "subtype")
		switch name {
		case "init", "status", "task_started", "task_progress", "task_notification", "api_retry", "compact_boundary", "notification":
		default:
			return
		}
		state := "updated"
		if name == "init" || name == "task_started" {
			state = "started"
		}
		if name == "task_notification" {
			state = "completed"
		}
		if ev["status"] == "failed" {
			state = "failed"
		}
		if name == "task_started" || name == "task_notification" || name == "task_progress" {
			active := name != "task_notification" && state != "failed" && ev["status"] != "stopped" && ev["status"] != "completed"
			p.agentTask(id, str(ev, "task_id"), str(ev, "task_type"), active, d)
			numbers(d, object(ev["usage"]), "duration_ms", "tool_uses")
		}
		if id == "" {
			id = str(ev, "task_id")
		}
		for _, k := range []string{"model", "claude_code_version", "status", "task_id", "permissionMode"} {
			if s := str(ev, k); displayID(s) {
				d[k] = s
			}
		}
		if tool := toolName(str(ev, "last_tool_name")); displayID(tool) {
			d["tool"] = tool
		}
		numbers(d, ev, "attempt", "max_retries", "retry_delay_ms", "error_status")
		var text string
		switch name {
		case "task_notification", "task_progress", "task_started":
			text = cmp.Or(str(ev, "summary"), str(ev, "description"))
		case "notification":
			text = str(ev, "message")
		case "api_retry":
			text = failure(ev, d)
		}
		p.send("status", event, id, state, name, text, d)
	case "tool_use_summary":
		p.send("status", event, id, "completed", event, str(ev, "summary"), d)
	case "tool_progress":
		// Repeated elapsed-time heartbeats should not use the replay budget.
		if n, ok := ev["elapsed_time_seconds"].(float64); ok && id != "" {
			tick := int(n / 10)
			if p.lastTool == id && p.lastTick == tick {
				return
			}
			p.lastTool, p.lastTick = id, tick
		}
		numbers(d, ev, "elapsed_time_seconds")
		p.send("tool", event, id, "updated", toolName(str(ev, "tool_name")), "", d)
	case "assistant", "user":
		if ev["error"] != nil {
			p.send("error", event, "", "failed", "", failure(ev, d), d)
			return
		}
		msg := object(ev["message"])
		for _, part := range array(msg["content"]) {
			c := object(part)
			d := fields{}
			if parent := str(ev, "parent_tool_use_id"); displayID(parent) {
				d["parent_id"] = parent
				p.agentTask(parent, "", "", true, d)
			}
			switch {
			case event == "assistant" && c["type"] == "text":
				p.send("message", event, str(msg, "id"), "completed", "", str(c, "text"), d)
			case event == "assistant" && c["type"] == "tool_use":
				name, id := str(c, "name"), str(c, "id")
				p.start(id, name, object(c["input"]), d)
				p.send("tool", event, id, "started", toolName(name), "", d)
			case event == "user" && c["type"] == "tool_result":
				id := str(c, "tool_use_id")
				p.agentResult(id, object(ev["tool_use_result"]), c["is_error"] == true, d)
				name := p.finish(id, c["content"], d)
				state := "completed"
				if c["is_error"] == true {
					state = "failed"
				}
				p.send("tool", event, id, state, name, "", d)
			}
		}
	case "result":
		// The shell reports completion and elapsed time. Keep only actions
		// the person may need to take, never provider accounting.
		if denied := len(array(ev["permission_denials"])); denied > 0 {
			d["permission_denials"] = denied
		}
		if ev["is_error"] == true || str(ev, "subtype") != "" && ev["subtype"] != "success" {
			numbers(d, ev, "api_error_status")
			p.send("error", event, "", "failed", str(ev, "subtype"), failure(ev, d), d)
		} else if len(d) > 0 {
			p.send("status", event, "", "completed", "permission_denials", "", d)
		}
	}
}

func (p *reporter) codex(event string, ev fields) {
	switch event {
	case "thread.started", "turn.started":
		if event == "thread.started" {
			p.children.parent = str(ev, "thread_id")
		}
		d := fields{}
		if model := str(ev, "model"); displayID(model) {
			d["model"] = model
		}
		p.send("status", event, "", "started", event, "", d)
	case "turn.failed", "error":
		if msg := str(ev, "message"); event == "error" && reconnect.MatchString(msg) {
			p.send("status", event, "", "updated", "retry", msg, nil)
			return
		}
		d := fields{}
		p.send("error", event, "", "failed", "", failure(ev, d), d)
	case "item.started", "item.updated", "item.completed":
		item := object(ev["item"])
		name, id := str(item, "type"), str(item, "id")
		kind, state := "tool", strings.TrimPrefix(event, "item.")
		exit, _ := item["exit_code"].(float64)
		if item["status"] == "failed" || item["status"] == "declined" || exit != 0 {
			state = "failed"
		}
		d := fields{}
		numbers(d, item, "duration_ms", "exit_code")
		switch name {
		case "agent_message":
			if event == "item.completed" {
				p.send("message", event, id, state, "", str(item, "text"), nil)
			}
			return
		case "mcp_tool_call", "command_execution":
			if event == "item.updated" {
				return
			}
			if name == "mcp_tool_call" {
				if item["error"] != nil {
					state = "failed"
				}
				name = str(item, "tool")
				if server := str(item, "server"); server == "webapps" {
					name = "mcp__webapps__" + name
				} else {
					name = "mcp_tool_call"
				}
			}
			if event == "item.started" || p.tools[id] == "" {
				in := item
				if item["type"] == "mcp_tool_call" {
					in = object(item["arguments"])
				}
				p.start(id, name, in, d)
			} else if p.tools[id] != name {
				// A mismatched completion must never inherit permission to show
				// the result of a previously announced WebApps operation.
				delete(p.tools, id)
			}
			if event == "item.completed" {
				out := item["aggregated_output"]
				if item["type"] == "mcp_tool_call" {
					out = object(item["result"])["content"]
				}
				p.finish(id, out, d)
			}
			name = toolName(name)
		case "todo_list", "file_change":
			key := "changes"
			if name == "todo_list" {
				kind, key = "plan", "items"
			}
			items := array(item[key])
			if len(items) > maxDetailRows {
				d["item_count"], d["private_details"] = len(items), true
				break
			}
			var rows []any
			left := maxToolText
			for _, entry := range items {
				x := object(entry)
				row := fields{}
				if key == "items" {
					text := str(x, "text")
					left -= len(text)
					if left < 0 {
						d["item_count"], d["private_details"] = len(items), true
						break
					}
					detail(row, "text", text)
					if row["private_text"] == true {
						d["private_text"] = true
					}
					row["completed"] = x["completed"] == true
				} else {
					detail(row, "path", str(x, "path"))
					if op := str(x, "kind"); displayID(op) {
						row["kind"] = op
					}
				}
				rows = append(rows, row)
			}
			d[key] = rows
		case "web_search":
			detail(d, "query", str(item, "query"))
		case "collab_tool_call":
			p.children.codex(item, d, event == "item.completed")
		case "error":
			// An error item can be a recoverable notice. Only the turn event
			// establishes whether the run itself succeeded.
			message := str(item, "message")
			name = "warning"
			if strings.HasPrefix(message, "Model metadata for ") && strings.Contains(message, "fallback metadata") {
				name = "model_metadata_fallback"
			}
			p.send("status", event, id, "updated", name, failure(item, d), d)
			return
		default:
			return
		}
		p.send(kind, event, id, state, name, "", d)
	}
}

// Runtime identifiers may include a model provider prefix, never a URL.
func displayID(id string) bool { return plainID.MatchString(id) && !strings.Contains(id, "://") }
