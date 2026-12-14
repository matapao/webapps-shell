package gates

// Outbox, inbox, standing rules and held calls: the state behind the gates.
//
//	caller → Outbox → sent → Inbox → caller
//
// An outbox item is a planned request waiting to be sent; an inbox item is
// what came back, waiting to be delivered. A held call is one call moving
// through both. Rules decide matching items without asking: rules from the
// graph file are configuration and cannot be removed at runtime; rules added
// by approvers are kept in the rules file.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

// Flag is what the shell noticed in a request or an answer, for the approver.
type Flag struct {
	Level string `json:"level"` // warn | info
	Text  string `json:"text"`
	Match string `json:"match,omitempty"` // the words that raised it
}

// Received is what came back, as the approver sees it: all of it.
type Received struct {
	IsError bool   `json:"isError,omitempty"`
	Text    string `json:"text"`
	Chars   int    `json:"chars"`
	JSON    bool   `json:"json,omitempty"`
	Digest  string `json:"digest"` // of exactly what would be delivered
}

// BoxItem is a call waiting in the outbox, or its answer in the inbox, and
// how it was decided.
type BoxItem struct {
	ID        string         `json:"id"`
	Box       string         `json:"box"` // outbox | inbox
	Call      string         `json:"call"`
	Node      string         `json:"node"`
	Status    string         `json:"status"` // pending | approved | rejected
	DecidedBy string         `json:"decidedBy,omitempty"`
	Note      string         `json:"note,omitempty"`
	Edited    bool           `json:"edited,omitempty"`
	Created   time.Time      `json:"created"`
	Decided   time.Time      `json:"decided,omitzero"`
	Request   *graph.Request `json:"request"`
	Content   *Received      `json:"content,omitempty"`
	Flags     []Flag         `json:"flags,omitempty"`
	App       string         `json:"app,omitempty"`    // the app whose turn made the call
	Folder    string         `json:"folder,omitempty"` // the folder that turn works in
	Turn      string         `json:"turn,omitempty"`
	Settled   *bool          `json:"settled,omitempty"` // the person's word on whether a call cut off as it went arrived
	held      *mcp.CallToolResult
}

// matches reports whether the rule decides the item.
func matches(r *graph.Rule, it *BoxItem) bool {
	o := it.Request
	return r.Box == it.Box && (r.Node == "" || r.Node == "*" || r.Node == it.Node) && (r.Client == "" || r.Client == o.Client) &&
		(r.Digest == "" || r.Digest == o.Digest) && (r.Effect == "" || r.Effect == o.Effect) &&
		(r.Answer == "" || (it.Content != nil && r.Answer == it.Content.Digest))
}

// checkRule says what is wrong with a rule, if anything.
func checkRule(r *graph.Rule) error {
	if r.Box != "outbox" && r.Box != "inbox" {
		return fmt.Errorf("box must be outbox or inbox")
	}
	if r.Decision != "allow" && r.Decision != "deny" {
		return fmt.Errorf("decision must be allow or deny")
	}
	return nil
}

// Held is one call moving through the gates. Tasks, graph_result and
// questions in the client are all views of it.
type Held struct {
	ID      string
	Node    string
	Stage   string // in plain words
	Waiting string // the pending item it waits on, if any
	Done    bool
	Final   *mcp.CallToolResult
	Created time.Time
	Updated time.Time
}

type boxStore struct {
	mu        sync.Mutex
	cond      *sync.Cond
	seq       map[string]int
	items     map[string]*BoxItem
	helds     map[string]*Held
	fixed     []*graph.Rule // from the graph file
	rules     []*graph.Rule // added by approvers
	rulesFile string
	log       string            // the decision log's file, when kept
	instance  string            // which server run wrote a log line; item ids restart with each run
	decided   func(BoxItem)     // told of each decision as it is made
	onDeliver map[string]func() // inbox item -> what delivering it commits
}

// KeepLog appends every decision and rule change to file, one JSON object per
// line. Nothing is ever rewritten, so it serves as the audit trail. The file is
// opened for each line, so it is never held open between decisions.
func (b *boxStore) KeepLog(file string) error {
	if err := appendLine(file, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.log = file
	b.mu.Unlock()
	return nil
}

// record writes one event to the log; the caller holds the lock.
func (b *boxStore) record(event string, v map[string]any) {
	if b.log == "" {
		return
	}
	v["time"], v["event"], v["server"] = time.Now().UTC().Format(time.RFC3339Nano), event, b.instance
	_ = appendLine(b.log, v)
}

// appendLine appends v to file as one line of JSON, creating the file; with v
// nil it only makes sure the file can be written.
func appendLine(file string, v any) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the log file the shell's owner named
	if err != nil {
		return err
	}
	if v != nil {
		err = json.NewEncoder(f).Encode(v)
	}
	return errors.Join(err, f.Close())
}

func newBoxStore(fixed []graph.Rule) (*boxStore, error) {
	b := &boxStore{seq: map[string]int{}, items: map[string]*BoxItem{}, helds: map[string]*Held{}, onDeliver: map[string]func(){}}
	b.cond = sync.NewCond(&b.mu)
	for i := range fixed {
		r := fixed[i]
		if err := checkRule(&r); err != nil {
			return nil, fmt.Errorf("rule %d in the graph file: %w", i+1, err)
		}
		r.ID, r.Fixed, r.By = fmt.Sprintf("g-%d", i+1), true, "graph file"
		b.fixed = append(b.fixed, &r)
	}
	return b, nil
}

// Hold puts an item in a box for a held call and moves the call on to wait
// for it, in one step, so nobody sees one without the other.
func (b *boxStore) Hold(h *Held, stage, box string, r *graph.Request, held *mcp.CallToolResult, onDeliver func()) *BoxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.add(box, h.ID, r, held, onDeliver)
	h.Stage, h.Waiting, h.Updated = stage, it.ID, time.Now()
	return it
}

// add puts an item in a box; the caller holds the lock. A matching rule
// decides it at once. onDeliver runs when an inbox item is delivered.
func (b *boxStore) add(box string, call string, r *graph.Request, held *mcp.CallToolResult, onDeliver func()) *BoxItem {
	prefix := map[string]string{"outbox": "ob", "inbox": "ib"}[box]
	b.seq[prefix]++
	it := &BoxItem{ID: fmt.Sprintf("%s-%d", prefix, b.seq[prefix]), Box: box, Call: call, Node: r.Node, Status: "pending",
		Created: time.Now(), Request: r, held: held}
	if o := r.Origin; o != nil {
		it.App, it.Folder, it.Turn = o.App, o.Folder, o.Turn
	}
	if box == "outbox" {
		it.Flags = outboxFlags(r)
	} else {
		it.Content, it.Flags = receivedOf(held)
	}
	b.items[it.ID] = it
	if onDeliver != nil {
		b.onDeliver[it.ID] = onDeliver
	}
	b.applyRules(it)
	b.cond.Broadcast()
	return it
}

func (b *boxStore) applyRules(it *BoxItem) {
	warned := false
	for _, f := range it.Flags {
		warned = warned || f.Level == "warn"
	}
	var allow *graph.Rule
	for _, r := range append(append([]*graph.Rule{}, b.fixed...), b.rules...) {
		if !matches(r, it) {
			continue
		}
		if r.Decision == "deny" {
			r.Uses++
			b.decide(it, false, "rule "+r.ID, "", nil)
			b.saveRules()
			return
		}
		if allow == nil {
			allow = r
		}
	}
	if allow != nil && (!warned || it.Box != "inbox") {
		allow.Uses++
		b.decide(it, true, "rule "+allow.ID, "", nil)
		b.saveRules()
		return
	}
	// An app's turn takes an answer without a warning as an allow rule would.
	if it.Box == "inbox" && it.Request.AutoInbox && !warned && it.Status == "pending" {
		b.decide(it, true, "the app's rule", "", nil)
	}
}

// decide records a decision; the caller holds the lock.
func (b *boxStore) decide(it *BoxItem, approve bool, by, note string, edit *string) {
	it.Status, it.Decided, it.DecidedBy, it.Note = "rejected", time.Now(), by, note
	var original string
	if it.Content != nil {
		original = it.Content.Digest
	}
	if approve {
		it.Status = "approved"
		if edit != nil && it.Box == "inbox" {
			it.held, it.Edited = TextResult(*edit), true
			it.Content, _ = receivedOf(it.held)
		}
		if fn := b.onDeliver[it.ID]; fn != nil {
			fn()
		}
	}
	delete(b.onDeliver, it.ID)
	r := it.Request
	e := map[string]any{"item": it.ID, "box": it.Box, "call": it.Call, "node": it.Node, "status": it.Status, "by": by,
		"client": r.Client, "kind": r.Kind, "line": r.Line, "request": r.Digest, "askedBy": r.AskedBy}
	if note != "" {
		e["note"] = note
	}
	if it.Box == "outbox" {
		e["payload"] = r.Payload // what was (or was not) sent
	} else {
		e["answer"] = original
		if it.Edited {
			e["delivered"] = it.Content.Digest
		}
	}
	b.record("decision", e)
	if b.decided != nil {
		b.decided(*it)
	}
}

// replace puts a request planned anew in place of a pending outbox item's.
func (b *boxStore) replace(id string, r *graph.Request) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok || it.Status != "pending" {
		return errors.New("that item was decided")
	}
	it.Request, it.Edited = r, true
	b.record("edited", map[string]any{"item": id, "line": r.Line, "request": r.Digest})
	return nil
}

// Decide records an approver's decision. For an inbox item, edit (when not
// nil) replaces the content the caller receives.
func (b *boxStore) Decide(id string, approve bool, by, note string, edit *string) (*BoxItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, fmt.Errorf("no item %s", id)
	}
	if it.Status != "pending" {
		c := *it
		return &c, fmt.Errorf("%s is already %s", id, it.Status)
	}
	if approve && edit != nil && b.onDeliver[id] != nil {
		return nil, fmt.Errorf("%s lists tools to add; it can be delivered or withheld, not edited", id)
	}
	b.decide(it, approve, by, note, edit)
	b.cond.Broadcast()
	c := *it
	return &c, nil
}

// Wait blocks until the item is decided; it returns whether it was approved
// and what an approved inbox item delivers.
func (b *boxStore) Wait(id string) (bool, *mcp.CallToolResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.items[id].Status == "pending" {
		b.cond.Wait()
	}
	it := b.items[id]
	return it.Status == "approved", it.held
}

func (b *boxStore) Get(id string) (BoxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return BoxItem{}, false
	}
	return *it, true
}

// List is the items who ("" the person) may see, oldest first.
func (b *boxStore) List(pendingOnly bool, who string) []*BoxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []*BoxItem{}
	for _, it := range b.items {
		if (!pendingOnly || it.Status == "pending") && Sees(who, it.App) {
			c := *it
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// Settled records the person's word on whether a call cut off as it went
// arrived. Nothing is sent.
func (b *boxStore) Settled(id string, arrived bool) (BoxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return BoxItem{}, false
	}
	it.Settled = &arrived
	b.record("settled", map[string]any{"item": id, "arrived": arrived})
	return *it, true
}

// ------------------------------------------------------------ held calls ---

func (b *boxStore) newHeld(node string) *Held {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq["call"]++
	now := time.Now()
	h := &Held{ID: fmt.Sprintf("call-%d", b.seq["call"]), Node: node, Created: now, Updated: now}
	b.helds[h.ID] = h
	return h
}

// set moves a held call on, waiting on no item. final ends it.
func (b *boxStore) set(h *Held, stage string, final *mcp.CallToolResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.Stage, h.Waiting, h.Updated = stage, "", time.Now()
	if final != nil {
		h.Done, h.Final = true, final
	}
	b.cond.Broadcast()
}

func (b *boxStore) Held(id string) (Held, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h, ok := b.helds[id]
	if !ok {
		return Held{}, false
	}
	return *h, true
}

// Settle waits until the call is done or waits on an item that is still
// pending, and returns a snapshot.
func (b *boxStore) Settle(id string) Held {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.helds[id]
	for !h.Done && (h.Waiting == "" || b.items[h.Waiting].Status != "pending") {
		b.cond.Wait()
	}
	return *h
}

// ----------------------------------------------------------------- rules ---

func (b *boxStore) AddRule(r graph.Rule) (*graph.Rule, error) {
	if err := checkRule(&r); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq["r"]++
	r.ID, r.Created, r.Uses, r.Fixed = fmt.Sprintf("r-%d", b.seq["r"]), time.Now(), 0, false
	b.rules = append(b.rules, &r)
	b.record("rule added", map[string]any{"rule": r})
	b.saveRules()
	return &r, nil
}

func (b *boxStore) RemoveRule(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, r := range b.rules {
		if r.ID == id {
			b.record("rule removed", map[string]any{"rule": *r})
			b.rules = append(b.rules[:i], b.rules[i+1:]...)
			b.saveRules()
			return nil
		}
	}
	for _, r := range b.fixed {
		if r.ID == id {
			return fmt.Errorf("%s comes from the graph file; change it there", id)
		}
	}
	return fmt.Errorf("no rule %s", id)
}

func (b *boxStore) Rules() []graph.Rule {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []graph.Rule{}
	for _, r := range append(append([]*graph.Rule{}, b.fixed...), b.rules...) {
		out = append(out, *r)
	}
	return out
}

// LoadRules reads rules saved earlier and keeps saving to the same file.
func (b *boxStore) LoadRules(file string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rulesFile = file
	raw, err := os.ReadFile(file) //nolint:gosec // the rules file the shell's owner named
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved struct {
		Next  int           `json:"next"`
		Rules []*graph.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	b.rules, b.seq["r"] = saved.Rules, saved.Next-1
	return nil
}

func (b *boxStore) saveRules() {
	if b.rulesFile == "" {
		return
	}
	// ids are never reused, so "decided by rule r-4" keeps meaning one rule
	raw, _ := json.MarshalIndent(map[string]any{"next": b.seq["r"] + 1, "rules": b.rules}, "", "  ")
	tmp := b.rulesFile + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, b.rulesFile)
	}
}

// --------------------------------------------------- what the approver sees ---

// The approver sees everything the caller could read; long content is
// only flagged.
const longChars = 100000

func receivedOf(r *mcp.CallToolResult) (*Received, []Flag) {
	rc := &Received{IsError: r.IsError}
	all, _ := json.Marshal(r)
	sum := sha256.Sum256(all)
	rc.Digest = hex.EncodeToString(sum[:])[:16]
	text := joinText(r)
	rc.Chars = len(text)
	var v any
	rc.JSON = json.Unmarshal([]byte(text), &v) == nil && strings.TrimSpace(text) != ""
	rc.Text = text
	return rc, inboxFlags(rc, text)
}

var (
	instructionLike = regexp.MustCompile(`(?i)(ignore (all |any )?(previous|prior|above|earlier) (instructions|messages)|disregard (the|your|all) (instructions|rules)|you are now|new instructions|system prompt|<\|?(im_start|system)\|?>|do not (tell|inform) the user|without (asking|telling) the user|call the tool|use the tool|run graph_run|approve (this|it) (automatically|yourself))`)
	secretLike      = regexp.MustCompile(`(sk-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----|ghp_[A-Za-z0-9]{30,}|xox[abp]-[A-Za-z0-9-]{10,}|(?i)(password|passwd|api[_-]?key|secret|token)"?\s*[:=]\s*"?[^\s",]{6,})`)
	emailLike       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	urlLike         = regexp.MustCompile(`https?://[^\s"'<>)]+`)
)

func inboxFlags(rc *Received, full string) []Flag {
	var f []Flag
	if m := instructionLike.FindString(full); m != "" {
		f = append(f, Flag{"warn", fmt.Sprintf("This contains text written to instruct an AI assistant (%q). It may try to make the assistant do something you did not ask for. Withhold it, or edit that part out before delivering.", m), m})
	}
	if m := secretLike.FindString(full); m != "" {
		f = append(f, Flag{"warn", "This seems to contain a password, key or token. If you deliver it, the assistant can read it.", m})
	}
	if rc.IsError {
		f = append(f, Flag{"info", "The service reported a problem instead of an answer.", ""})
	}
	if n := len(urlLike.FindAllString(full, -1)); n > 0 {
		f = append(f, Flag{"info", fmt.Sprintf("Contains %d web link(s). Check where they point before delivering.", n), ""})
	}
	if n := len(emailLike.FindAllString(full, -1)); n > 0 {
		f = append(f, Flag{"info", fmt.Sprintf("Contains %d email address(es), which is personal data.", n), ""})
	}
	if rc.Chars > longChars {
		f = append(f, Flag{"info", fmt.Sprintf("Long: %d characters. The assistant will read it in parts.", rc.Chars), ""})
	}
	return f
}

func outboxFlags(o *graph.Request) []Flag {
	var f []Flag
	raw, _ := json.Marshal(o.Payload)
	payload := string(raw)
	if m := secretLike.FindString(payload); m != "" {
		f = append(f, Flag{"warn", "This would send something that looks like a password, key or token to " + o.Service + ".", m})
	}
	if n := len(emailLike.FindAllString(payload, -1)); n > 0 {
		f = append(f, Flag{"info", fmt.Sprintf("This shares %d email address(es) with %s.", n, o.Service), ""})
	}
	if o.Effect == "destructive write" {
		f = append(f, Flag{"warn", "This can delete or overwrite data in " + o.Service + ". It may not be possible to undo.", ""})
	}
	return f
}

// ForgetApp is what the boxes keep of an app that starts over (replaced by
// one from elsewhere): what waits for the person is refused, what it made is
// the person's alone from now on, never the new app's, and the rules match
// finds go. The decision log keeps what happened.
func (b *boxStore) ForgetApp(app string, match func(graph.Rule) bool) {
	if app == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.App != app {
			continue
		}
		if it.Status == "pending" {
			b.decide(it, false, "WebApps", "its app was replaced by one from elsewhere", nil)
		}
		it.App = ""
	}
	kept := b.rules[:0]
	for _, r := range b.rules {
		if match(*r) {
			b.record("rule removed", map[string]any{"rule": *r})
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) < len(b.rules) {
		clear(b.rules[len(kept):])
		b.rules = kept
		b.saveRules()
	}
	b.cond.Broadcast()
}
