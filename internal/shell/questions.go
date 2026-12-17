package shell

import (
	"context"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

const (
	askUserTool = "ask_user"
	maxQuestion = 4096
	maxChoice   = 512
	maxAnswer   = 16384
)

// The owner's Assistant and editor ask through their own turn. An answer
// supplies text only. It cannot grant permission to run a tool.
func (ts *turns) addQuestionTool(srv toolServer, t *turn) {
	ts.questionTool(srv, t, t.spec.Runtime)
}

func (ts *turns) addHelperQuestionTool(srv toolServer, t *turn) {
	ts.questionTool(srv, t, t.spec.Helper)
}

func (ts *turns) questionTool(srv toolServer, t *turn, runtime string) {
	if t.spec.App != "shell" {
		return
	}
	schema := objectSchema(map[string]any{
		"question": map[string]any{"type": "string", "minLength": 1, "maxLength": maxQuestion},
		"options": map[string]any{"type": "array", "maxItems": 12, "uniqueItems": true,
			"items": map[string]any{"type": "string", "minLength": 1, "maxLength": maxChoice}},
		"multiple": map[string]any{"type": "boolean"},
	}, "question")
	schema["additionalProperties"] = false
	srv.AddTool(&mcp.Tool{Name: askUserTool, Title: "Ask the person", InputSchema: schema,
		Description: "Ask one clarifying question and wait for the person's reply. Optionally offer choices, with multiple true to allow several. The person can always write an answer. Never request secrets or permission to run a tool."},
		toolHandler(func(ctx context.Context, args map[string]any) *mcp.CallToolResult {
			if !validQuestion(args) {
				return errorResult("Give a question and optional text choices.")
			}
			shown, _ := graph.Redact(args).(map[string]any)
			if !validQuestion(shown) {
				return errorResult("The choices must be distinct after redaction.")
			}
			return ts.pageCall(ctx, t, askUserTool, shown, "", runtime)
		}))
}

func validQuestion(args map[string]any) bool {
	for key := range args {
		if key != "question" && key != "options" && key != "multiple" {
			return false
		}
	}
	options, present := args["options"]
	return questionText(args["question"], maxQuestion) && optionalBool(args, "multiple") && (!present || validChoices(options, false))
}

func optionalBool(obj map[string]any, key string) bool {
	v, present := obj[key]
	_, ok := v.(bool)
	return !present || ok
}

func questionText(v any, limit int) bool {
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= limit
}

func optionalText(obj map[string]any, key string, limit int) bool {
	v, present := obj[key]
	s, ok := v.(string)
	return !present || ok && utf8.RuneCountInString(s) <= limit
}

func validChoices(raw any, native bool) bool {
	options, ok := raw.([]any)
	if !ok || len(options) > 12 || native && (len(options) < 2 || len(options) > 4) {
		return false
	}
	seen := make(map[string]bool)
	for _, option := range options {
		if native {
			o, _ := option.(map[string]any)
			if !optionalText(o, "description", maxQuestion) || !optionalText(o, "preview", maxAnswer) {
				return false
			}
			option = o["label"]
		}
		label, _ := option.(string)
		if !questionText(label, maxChoice) || seen[label] {
			return false
		}
		seen[label] = true
	}
	return true
}

func questionResult(a funcAnswer) *mcp.CallToolResult {
	text, _ := a.Result.(string)
	if a.Error != "" || !questionText(text, maxAnswer) {
		return errorResult("The person did not answer.")
	}
	return textResult(text)
}

// The receipt reports what WebApps accepted, never what the page claimed.
func answerState(question, accepted bool) string {
	if question {
		if accepted {
			return "answered"
		}
		return "skipped"
	}
	if accepted {
		return "allowed"
	}
	return "denied"
}

// Only Claude's AskUserQuestion accepts extra input from the page. Claude
// keys answers by the original question. The page sees the redacted text,
// so two questions that look the same cannot safely be answered.
func permissionAnswer(args, answer map[string]any) map[string]any {
	deny := map[string]any{"behavior": "deny", "message": "Permission denied"}
	if answer["behavior"] != "allow" {
		return deny
	}
	allow := map[string]any{"behavior": "allow", "updatedInput": args["input"]}
	if args["tool_name"] != "AskUserQuestion" {
		return allow
	}
	input, _ := args["input"].(map[string]any)
	questions, _ := input["questions"].([]any)
	replies, _ := answer["answers"].(map[string]any)
	if len(questions) < 1 || len(questions) > 4 || len(replies) != len(questions) {
		return deny
	}
	answers := make(map[string]string, len(questions))
	remaining := maps.Clone(replies)
	for _, raw := range questions {
		q, _ := raw.(map[string]any)
		text, _ := q["question"].(string)
		if !questionText(text, maxQuestion) || !optionalText(q, "header", 128) ||
			!optionalBool(q, "multiSelect") || !validChoices(q["options"], true) {
			return deny
		}
		shown, _ := graph.Redact(text).(string)
		reply, _ := remaining[shown].(string)
		if !questionText(reply, maxAnswer) {
			return deny
		}
		answers[text] = reply
		delete(remaining, shown)
	}
	updated := maps.Clone(input)
	updated["answers"] = answers
	allow["updatedInput"] = updated
	return allow
}
