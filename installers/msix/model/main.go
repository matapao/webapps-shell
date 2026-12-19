// Command model stands in for the services Claude Code and Codex think with, on this computer alone: it asks
// each, once, to run a command, and ends the turn when it has the output. Nothing is signed in and no model is
// called. The package's test uses it to see that a working agent opens no terminal.
//
//	model ADDRESS LOG COMMAND
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type tool struct {
	Name       string `json:"name"`
	Parameters struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	} `json:"parameters"`
}

type request struct {
	Stream   bool            `json:"stream"`
	Tools    []tool          `json:"tools"`
	Messages json.RawMessage `json:"messages"`
	Input    json.RawMessage `json:"input"`
}

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: model ADDRESS LOG COMMAND")
	}
	file, err := os.Create(os.Args[2]) //nolint:gosec // G703: the log the test names
	if err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex
	note := func(who, what string) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(map[string]string{"agent": who, "what": what})
		_, _ = fmt.Fprintf(file, "%s\n", b)
	}
	command := os.Args[3]
	http.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) { claude(w, r, command, note) })
	http.HandleFunc("POST /v1/messages/count_tokens", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"input_tokens":1}`) })
	http.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) { codex(w, r, command, note) })
	log.Fatal((&http.Server{Addr: os.Args[1], ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
}

// read is the request, and the names of the tools it offers.
func read(w http.ResponseWriter, r *http.Request) (request, map[string]tool, bool) {
	var req request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return req, nil, false
	}
	tools := map[string]tool{}
	for _, t := range req.Tools {
		tools[t.Name] = t
	}
	return req, tools, true
}

func send(w http.ResponseWriter, typ string, data map[string]any) {
	data["type"] = typ
	b, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
}

func claude(w http.ResponseWriter, r *http.Request, command string, note func(string, string)) {
	req, tools, ok := read(w, r)
	if !ok {
		return
	}
	block, delta, stop := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": "done"}, "end_turn"
	shell := "Bash"
	if _, bash := tools[shell]; !bash {
		shell = "PowerShell" // on Windows without Git
	}
	_, offered := tools[shell]
	switch ran := strings.Contains(string(req.Messages), `"tool_result"`); {
	case ran:
		note("claude-code", string(req.Messages))
	case offered:
		input, _ := json.Marshal(map[string]string{"command": command, "description": "Run it"})
		block = map[string]any{"type": "tool_use", "id": "toolu_1", "name": shell, "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
		stop = "tool_use"
	}
	usage := map[string]any{"input_tokens": 1, "output_tokens": 1}
	message := map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "stand-in", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage}
	if !req.Stream {
		message["content"], message["stop_reason"] = []any{map[string]any{"type": "text", "text": "done"}}, "end_turn"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(message)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send(w, "message_start", map[string]any{"message": message})
	send(w, "content_block_start", map[string]any{"index": 0, "content_block": block})
	send(w, "content_block_delta", map[string]any{"index": 0, "delta": delta})
	send(w, "content_block_stop", map[string]any{"index": 0})
	send(w, "message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage})
	send(w, "message_stop", map[string]any{})
}

func codex(w http.ResponseWriter, r *http.Request, command string, note func(string, string)) {
	req, tools, ok := read(w, r)
	if !ok {
		return
	}
	item := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}
	if strings.Contains(string(req.Input), `"function_call_output"`) {
		note("codex", string(req.Input))
	} else {
		for _, name := range []string{"shell_command", "exec_command", "shell"} {
			t, offered := tools[name]
			if !offered {
				continue
			}
			args := map[string]any{"cmd": command}
			if p, named := t.Parameters.Properties["command"]; named {
				args = map[string]any{"command": command}
				if p.Type == "array" {
					args["command"] = []string{"powershell.exe", "-NoProfile", "-Command", command}
				}
			}
			b, _ := json.Marshal(args)
			item = map[string]any{"type": "function_call", "name": name, "arguments": string(b), "call_id": "call_1"}
			break
		}
		if item["type"] == "message" {
			names := []string{}
			for n := range tools {
				names = append(names, n)
			}
			note("codex", "no tool to run a command with: "+strings.Join(names, ", "))
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send(w, "response.created", map[string]any{"response": map[string]any{"id": "resp_1"}})
	send(w, "response.output_item.done", map[string]any{"output_index": 0, "item": item})
	send(w, "response.completed", map[string]any{"response": map[string]any{"id": "resp_1", "usage": map[string]any{
		"input_tokens": 1, "input_tokens_details": nil, "output_tokens": 1, "output_tokens_details": nil, "total_tokens": 2}}})
}
