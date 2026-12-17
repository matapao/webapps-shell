package shell

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func progressTurn(t *testing.T) *turn {
	tr := &turn{spec: turnSpec{App: "shell"}, cancel: func() { t.Error("optional progress cancelled the turn") }}
	tr.cond = sync.NewCond(&tr.mu)
	return tr
}

func TestProgressOwnerOnly(t *testing.T) {
	tr := progressTurn(t)
	details := map[string]any{"password": "PRIVATE", "url": "https://example.org/PRIVATE"}
	p := map[string]any{"kind": "message", "text": "Reading\nBearer PRIVATE", "details": details}
	tr.spec.App = "demo"
	tr.progress(p)
	if len(tr.events) != 0 {
		t.Fatal("an app received the owner's timeline")
	}
	tr.spec.App = "shell"
	tr.progress(p)
	b := tr.events[0].Data
	if bytes.Contains(b, []byte("PRIVATE")) || !bytes.Contains(b, []byte(`Reading\n[redacted]`)) || !bytes.Contains(b, []byte(`"at":`)) {
		t.Fatal("incorrect progress redaction or timestamp")
	}
	if details["password"] != "PRIVATE" || p["at"] != nil {
		t.Fatal("changed the runtime input")
	}
	_, finish := newShell(t).editTurn(ownerChat)
	if done := finish("Reading Bearer PRIVATE"); done["text"] != "Reading [redacted]" {
		t.Fatal("unexpected owner completion")
	}
}

func TestProgressBudgetReservesDialogueAndQuestions(t *testing.T) {
	tr := progressTurn(t)
	for range maxEvents {
		tr.progress(map[string]any{"kind": "tool", "state": "updated"})
	}
	tr.progress(map[string]any{"kind": "message", "text": "Still working"})
	tr.emit("call", map[string]any{"name": askUserTool})
	tr.emit("done", map[string]any{"ok": true, "text": "Finished"})
	limited, size := 0, 0
	for i, ev := range tr.events {
		if ev.ID != i+1 {
			t.Fatal("replay IDs skipped")
		}
		size += len(ev.Data)
		if bytes.Contains(ev.Data, []byte(`"event":"display_limit"`)) {
			limited++
		}
	}
	last := tr.events[len(tr.events)-3:]
	if limited != 1 || size != tr.eventBytes || size > maxEventBytes || len(tr.events) > maxEvents || tr.overflow ||
		!bytes.Contains(last[0].Data, []byte("Still working")) || last[1].Name != "call" || last[2].Name != "done" {
		t.Fatal("progress displaced dialogue or a required event")
	}
}

func TestProgressLargeFinalAnswer(t *testing.T) {
	tr := progressTurn(t)
	// Escaping each '<' makes this larger than half the replay budget.
	text := strings.Repeat("<", 400<<10)
	tr.progress(map[string]any{"kind": "message", "text": text})
	tr.emit("done", map[string]any{"ok": true, "text": text})
	var done struct {
		OK   bool
		Text string
	}
	if tr.overflow || len(tr.events) != 2 || !tr.displayLimit || json.Unmarshal(tr.events[1].Data, &done) != nil || !done.OK || done.Text != text {
		t.Fatal("repeated progress lost the final answer")
	}

	tr = progressTurn(t)
	text = strings.Repeat("x", maxEventBytes+1)
	tr.progress(map[string]any{"kind": "message", "text": text})
	tr.emit("done", map[string]any{"ok": true, "text": text})
	if !tr.overflow || len(tr.events) != 2 || !bytes.Contains(tr.events[1].Data, []byte(`"ok":false`)) {
		t.Fatal("a genuinely oversized final result must fail")
	}
}

func TestProgressReservesNewFinalAnswer(t *testing.T) {
	tr := progressTurn(t)
	// More than 3 MiB of escaped messages precede a different 1.5 MiB reply.
	p := map[string]any{"kind": "message", "text": strings.Repeat("<", 64<<10)}
	for range 8 {
		tr.progress(p)
	}
	text := strings.Repeat("x", 1536<<10)
	tr.emit("done", map[string]any{"ok": true, "text": text})
	last := tr.events[len(tr.events)-1]
	if !tr.displayLimit || tr.overflow || tr.eventBytes > maxEventBytes || last.Name != "done" || !bytes.Contains(last.Data, []byte(text)) {
		t.Fatal("optional progress crowded out the final answer")
	}
}
