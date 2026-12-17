package agentruntimes

// One observer per parent run. A missing count means this CLI has not
// confirmed any running child. A tool request alone proves nothing.
type children struct {
	parent  string
	running map[string]bool
	// Claude may refer to the same child by tool call ID or task ID.
	calls map[string]string
}

func (a *children) set(id string, active bool) {
	if id == a.parent || !displayID(id) {
		return
	}
	if !active {
		delete(a.running, id)
		return
	}
	if a.running == nil {
		a.running = make(map[string]bool)
	}
	a.running[id] = true
}

// A collaboration tool's status describes the call itself. The separate
// states describe individual children. Ignore prompts and child messages.
func (a *children) codex(item, details fields, completed bool) {
	details["agent"] = true
	states := object(item["agents_states"])
	receivers := array(item["receiver_thread_ids"])
	if len(states) > maxDetailRows || len(receivers) > maxDetailRows {
		details["child_count"], details["private_details"] = len(receivers), true
		return
	}
	tool := str(item, "tool")
	if displayID(tool) {
		details["tool"] = tool
	}
	for id, raw := range states {
		if id == item["sender_thread_id"] {
			continue
		}
		switch object(raw)["status"] {
		case "running":
			if item["status"] != "failed" {
				a.set(id, true)
			}
		case "pending_init", "interrupted", "completed", "errored", "failed", "shutdown", "not_found", "closed":
			a.set(id, false)
		}
	}
	var ids []any
	for _, v := range receivers {
		id, _ := v.(string)
		if !displayID(id) || id == a.parent || id == item["sender_thread_id"] {
			continue
		}
		ids = append(ids, id)
		// A successful close can report the status just before closing.
		if completed && item["status"] == "completed" && (tool == "close_agent" || tool == "interrupt_agent") {
			a.set(id, false)
		}
	}
	if len(ids) > 0 {
		details["children"] = ids
	}
}

func agentTool(name string) bool { return name == "Agent" || name == "Task" }

// A typed start or an observed child message confirms work. A task ID
// without its type or a known Agent call could also identify a shell job.
func (p *reporter) agentTask(call, task, taskType string, active bool, d fields) {
	a := &p.children
	if taskType != "" && taskType != "local_agent" && taskType != "remote_agent" {
		return
	}
	if !displayID(task) {
		task = ""
	}
	if ref := a.calls[task]; ref != "" {
		call = ref
	} else if taskType == "" && !agentTool(p.tools[call]) && !a.running[call] && !a.running[task] {
		return
	}
	if !displayID(call) {
		call = task
	}
	if call == "" {
		return
	}
	if task != "" && active {
		if a.calls == nil {
			a.calls = make(map[string]string)
		}
		a.calls[task] = call
	}
	d["agent"] = true
	a.set(call, active)
	if !active {
		for id, ref := range a.calls {
			if ref == call {
				delete(a.calls, id)
			}
		}
	}
}

func (p *reporter) agentResult(id string, response fields, failed bool, d fields) {
	switch name := p.tools[id]; {
	case agentTool(name):
		active := !failed && (response["status"] == "async_launched" || response["status"] == "remote_launched")
		task := str(response, "agentId")
		if task == "" {
			task = str(response, "taskId")
		}
		p.agentTask(id, task, "", active, d)
	case name == "TaskStop" && !failed:
		p.agentTask("", str(response, "task_id"), str(response, "task_type"), false, d)
	}
}
