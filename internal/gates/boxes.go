package gates

// Outbox, inbox, standing rules and held calls: the state behind the gates.
//
//	caller → Outbox → sent → Inbox → caller
//
// An outbox item is a planned request waiting to be sent; an inbox item is
// what came back, waiting to be delivered. A held call is one call moving
// through both. Rules decide matching items without asking: rules from the
// graph file are configuration and cannot be removed at runtime; rules added
// by approvers are kept in the rules file unless tied to a temporary instance.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

// Flag is what the shell noticed in a request or an answer, for the approver.
type Flag struct {
	Level string `json:"level"` // warn | info
	Text  string `json:"text"`
	Match string `json:"match,omitempty"` // the words that raised it
	Code  string `json:"code,omitempty"`
	Count int    `json:"count,omitempty"`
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
	Borrowed    bool           `json:"borrowed,omitempty"`
	ID          string         `json:"id"`
	Box         string         `json:"box"` // outbox | inbox
	Call        string         `json:"call"`
	Node        string         `json:"node"`
	Status      string         `json:"status"` // pending | approved | rejected
	DecidedBy   string         `json:"decidedBy,omitempty"`
	Note        string         `json:"note,omitempty"`
	Edited      bool           `json:"edited,omitempty"`
	Created     time.Time      `json:"created"`
	Decided     time.Time      `json:"decided,omitzero"`
	Request     *graph.Request `json:"request"`
	Content     *Received      `json:"content,omitempty"`
	Flags       []Flag         `json:"flags,omitempty"`
	App         string         `json:"app,omitempty"`      // the app whose turn made the call
	Instance    string         `json:"instance,omitempty"` // the app's allocated connector instance
	Folder      string         `json:"folder,omitempty"`   // the folder that turn works in
	Turn        string         `json:"turn,omitempty"`
	Interrupted bool           `json:"interrupted,omitempty"` // send stopped before the service answered
	AuditFailed bool           `json:"auditFailed,omitempty"`
	Settled     *bool          `json:"settled,omitempty"` // the person's word on whether a call cut off as it went arrived
	held        *mcp.CallToolResult
}

// matches reports whether the rule decides the item.
func matches(r *graph.Rule, it *BoxItem) bool {
	o := it.Request
	if r.Decision == "allow" && (it.Borrowed || it.Instance != "") && (r.Caller == "" || r.Target == "") {
		return false
	}
	return (r.Caller == "" || r.Caller == o.Caller) && (r.Target == "" || r.Target == o.Target) && r.Box == it.Box && (r.Node == "" || r.Node == "*" || r.Node == it.Node) && (r.Client == "" || r.Client == o.Client) &&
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
	Owner    string
	scope    string
	provider string
	ctx      context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	ID       string
	Node     string
	Stage    string // in plain words
	Waiting  string // the pending item it waits on, if any
	sending  string // approved outbox item being sent
	Done     bool
	Final    *mcp.CallToolResult
	Created  time.Time
	Updated  time.Time
}

type boxStore struct {
	mu        sync.Mutex
	cond      *sync.Cond
	seq       map[string]int
	items     map[string]*BoxItem
	helds     map[string]*Held // nil once the server closes
	workers   sync.WaitGroup
	fixed     []*graph.Rule               // from the graph file
	rules     []*graph.Rule               // added by approvers
	temporary map[*graph.Rule]func() bool // instance-specific allowances and their withdrawal subscriptions
	rulesFile string
	log       string                  // the decision log's file, when kept
	instance  string                  // which server run wrote a log line
	decided   func(BoxItem)           // told of each decision as it is made
	onDeliver map[string]func() error // inbox item -> what delivering it commits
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
func (b *boxStore) record(event string, v map[string]any) bool {
	if b.log == "" {
		return true
	}
	v["time"], v["event"], v["server"] = time.Now().UTC().Format(time.RFC3339Nano), event, b.instance
	if err := appendLine(b.log, v); err != nil {
		slog.Error("Could not write to the decision log", "event", event)
		return false
	}
	return true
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
	b := &boxStore{
		seq: map[string]int{}, items: map[string]*BoxItem{}, helds: map[string]*Held{},
		onDeliver: map[string]func() error{}, temporary: make(map[*graph.Rule]func() bool),
	}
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
func (b *boxStore) Hold(h *Held, stage, box string, r *graph.Request, held *mcp.CallToolResult, onDeliver func() error) *BoxItem {
	// Scanning large answers should not block decisions on unrelated calls.
	it := &BoxItem{Box: box, Call: h.ID, Node: r.Node, Status: "pending", Request: r, held: held}
	if o := r.Origin; o != nil {
		it.App, it.Folder, it.Turn = o.App, o.Folder, o.Turn
		it.Instance, it.Borrowed = o.Instance, r.Borrowed()
	}
	if box == "outbox" {
		it.Flags = outboxFlags(r)
	} else {
		it.Content, it.Flags = receivedOf(held)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.helds[h.ID] != h || h.Done {
		return nil
	}
	prefix := map[string]string{"outbox": "ob", "inbox": "ib"}[box]
	b.seq[prefix]++
	it.ID = fmt.Sprintf("%s-%d-%s", prefix, b.seq[prefix], RandID())
	it.Created = time.Now()
	b.items[it.ID] = it
	if onDeliver != nil {
		b.onDeliver[it.ID] = onDeliver
	}
	b.applyRules(it)
	h.sending = ""
	h.Stage, h.Waiting, h.Updated = stage, it.ID, time.Now()
	b.cond.Broadcast()
	return it
}

// matchingRule returns the first allow unless any rule denies this item.
// Reuse the same precedence for automatic decisions and pending edits.
func (b *boxStore) matchingRule(it *BoxItem) *graph.Rule {
	var allow *graph.Rule
	for _, rules := range [][]*graph.Rule{b.fixed, b.rules} {
		for _, r := range rules {
			if !matches(r, it) {
				continue
			}
			if r.Decision == "deny" {
				return r
			}
			if allow == nil {
				allow = r
			}
		}
	}
	if allow == nil && it.Instance != "" {
		for r := range b.temporary {
			if matches(r, it) {
				return r
			}
		}
	}
	return allow
}

func (b *boxStore) denies(it *BoxItem) bool {
	r := b.matchingRule(it)
	return r != nil && r.Decision == "deny"
}

func (b *boxStore) applyRules(it *BoxItem) {
	r := b.matchingRule(it)
	denied := r != nil && r.Decision == "deny"
	if !denied && it.Box == "inbox" && slices.ContainsFunc(it.Flags, func(f Flag) bool { return f.Level == "warn" }) {
		return
	}
	if r != nil {
		r.Uses++
		b.decide(it, !denied, "rule "+r.ID, "", nil)
		if b.temporary[r] == nil {
			b.saveUses()
		}
	} else if it.Box == "inbox" && !it.Borrowed && it.Request.AutoInbox {
		b.decide(it, true, "the app's rule", "", nil)
	}
}

// decide records a decision; the caller holds the lock.
func (b *boxStore) decide(it *BoxItem, approve bool, by, note string, edit *BoxItem) {
	it.Status, it.Decided, it.DecidedBy, it.Note = "rejected", time.Now(), by, note
	var original string
	if it.Content != nil {
		original = it.Content.Digest
	}
	if approve {
		it.Status = "approved"
		if edit != nil {
			it.Request, it.Flags = edit.Request, edit.Flags
			it.held, it.Content, it.Edited = edit.held, edit.Content, true
		}
		if fn := b.onDeliver[it.ID]; fn != nil {
			if err := fn(); err != nil {
				it.held = ErrorResult("No tools added: %v", err)
				it.Content, it.Flags = receivedOf(it.held)
			}
		}
	}
	delete(b.onDeliver, it.ID)
	r := it.Request
	e := map[string]any{"item": it.ID, "box": it.Box, "call": it.Call, "node": it.Node, "status": it.Status, "by": graph.Redact(by),
		"client": r.Client, "kind": r.Kind, "request": r.Digest}
	if it.Instance != "" {
		e["instance"] = it.Instance
	}
	if it.Box == "inbox" {
		e["answer"] = original
		if it.Edited {
			e["delivered"] = it.Content.Digest
		}
	}
	it.AuditFailed = !b.record("decision", e)
	if b.decided != nil {
		b.decided(*it)
	}
}

// Decide records an approver's decision.
func (b *boxStore) Decide(id string, approve bool, by, note string, edit *string) (*BoxItem, error) {
	return b.resolve(id, approve, decision{By: by, Note: note, Text: edit}, nil, nil)
}

// resolve is the only transition out of pending. Validate everything before
// persisting a rule or publishing an edit. IDs are never reused and an edit
// always ends the decision, including for old clients with no digest.
func (b *boxStore) resolve(id string, approve bool, d decision, replacement *graph.Request, rule *graph.Rule) (*BoxItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return nil, fmt.Errorf("no item %s", id)
	}
	if it.Status != "pending" {
		return nil, fmt.Errorf("%s is already %s", id, it.Status)
	}
	if d.Instance != nil && *d.Instance != it.Instance {
		return nil, errors.New("the connector instance does not match")
	}
	expected := it.Request.Digest
	if it.Content != nil {
		expected = it.Content.Digest
	}
	if d.Digest != "" && d.Digest != expected {
		return nil, errors.New("item changed")
	}
	if d.Text != nil && (!approve || it.Box != "inbox" || b.onDeliver[id] != nil) {
		return nil, errors.New("only an ordinary answer can be edited")
	}
	if replacement != nil && (!approve || it.Box != "outbox" || replacement.Target != it.Request.Target || replacement.Caller != it.Request.Caller) {
		return nil, errors.New("the request changed")
	}
	proposed := *it
	var edit *BoxItem
	if replacement != nil {
		proposed.Request, proposed.Flags = replacement, outboxFlags(replacement)
		edit = &proposed
	} else if d.Text != nil {
		proposed.held = TextResult(*d.Text)
		proposed.Content, proposed.Flags = receivedOf(proposed.held)
		edit = &proposed
	}
	// A denial can have been added during review, or match only the
	// proposed bytes. Neither a one-shot approval nor "always" overrides it.
	if approve && (b.denies(it) || edit != nil && b.denies(edit)) {
		return nil, errors.New("a rule denies this call")
	}
	if rule != nil {
		// "Always" also decides the pending call. Never save or apply
		// a rule that would leave this very call waiting.
		if !matches(rule, it) {
			return nil, errors.New("the rule does not cover this call")
		}
		if it.Instance != "" {
			b.allowInstance(rule, it)
		} else if _, err := b.addRule(*rule); err != nil {
			return nil, err
		}
	}
	b.decide(it, approve, cmp.Or(d.By, "approver"), d.Note, edit)
	b.cond.Broadcast()
	c := *it
	return &c, nil
}

// Wait blocks until the item is decided; it returns whether it was approved
// and what an approved inbox item delivers.
func (b *boxStore) Wait(id string) (bool, *mcp.CallToolResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.items[id] != nil && b.items[id].Status == "pending" {
		b.cond.Wait()
	}
	it := b.items[id]
	if it == nil {
		return false, nil
	}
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
	slices.SortFunc(out, func(a, b *BoxItem) int { return a.Created.Compare(b.Created) })
	return out
}

// Settled records the person's word on whether a call cut off as it went
// arrived. Nothing is sent.
func (b *boxStore) Settled(id string, arrived bool) (BoxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok || it.Box != "outbox" || it.Status != "approved" || !it.Interrupted {
		return BoxItem{}, false
	}
	if it.Settled != nil {
		return *it, *it.Settled == arrived
	}
	it.Settled = &arrived
	if !b.record("settled", map[string]any{"item": id, "arrived": arrived}) {
		it.AuditFailed = true
	}
	return *it, true
}

// ------------------------------------------------------------ held calls ---

const (
	heldLifetime = time.Hour
	maxPerCaller = 128
	maxHeld      = 1024
)

func (b *boxStore) newHeld(node, owner, scope string) *Held {
	return b.newHeldFor(node, owner, scope, "")
}

func (b *boxStore) newHeldFor(node, owner, scope, provider string) *Held {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.helds == nil {
		return &Held{Done: true, Owner: owner, Final: ErrorResult("The shell has stopped.")}
	}
	count := 0
	var oldest, own *Held
	for _, h := range b.helds {
		if h.scope == scope {
			count++
		}
		if !h.Done {
			continue
		}
		if oldest == nil || h.Created.Before(oldest.Created) {
			oldest = h
		}
		if h.scope == scope && (own == nil || h.Created.Before(own.Created)) {
			own = h
		}
	}
	if count >= maxPerCaller || len(b.helds) >= maxHeld {
		// Under global pressure reuse this caller's own completed slot first.
		if count >= maxPerCaller || own != nil {
			oldest = own
		}
		if oldest == nil {
			return &Held{Done: true, Owner: owner, Final: ErrorResult("Too many pending calls, finish one before starting another.")}
		}
		b.expire(oldest)
	}
	now := time.Now()
	h := &Held{ID: "call-" + RandID(), Node: node, Owner: owner, scope: scope, provider: provider, Created: now, Updated: now}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	b.helds[h.ID] = h
	h.timer = time.AfterFunc(heldLifetime, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.expire(h)
	})
	return h
}

// Start a worker only while its call is live. Admission and shutdown use
// the same lock, so no worker can start once shutdown begins waiting.
func (b *boxStore) run(h *Held, work func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.helds[h.ID] == h && !h.Done {
		b.workers.Go(work)
	}
}

// expire drops both boxes, including callbacks and large answers, and wakes
// any waiter. The caller holds the lock.
func (b *boxStore) expire(h *Held) {
	if b.helds[h.ID] != h {
		return
	}
	h.timer.Stop()
	h.cancel()
	for id, it := range b.items {
		if it.Call != h.ID {
			continue
		}
		if it.Status == "pending" {
			b.decide(it, false, "expired", "", nil)
		}
		delete(b.onDeliver, id)
		delete(b.items, id)
	}
	delete(b.helds, h.ID)
	b.cond.Broadcast()
}

// sending records which item may need a settlement if the call is cut off.
func (b *boxStore) sending(h *Held, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.setLocked(h, "sent; waiting for the answer", nil) {
		return false
	}
	h.sending = id
	return true
}

// set moves a held call on, waiting on no item. final ends it.
func (b *boxStore) set(h *Held, stage string, final *mcp.CallToolResult) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.setLocked(h, stage, final)
}

func (b *boxStore) setLocked(h *Held, stage string, final *mcp.CallToolResult) bool {
	if b.helds[h.ID] != h || h.Done {
		return false
	}
	h.Stage, h.Waiting, h.Updated = stage, "", time.Now()
	if final != nil {
		if it := b.items[h.sending]; it != nil {
			it.Interrupted = true
		}
		h.Done, h.Final = true, final
		h.cancel()
	}
	b.cond.Broadcast()
	return true
}

func (b *boxStore) cancelCall(id, owner, by, reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.helds[id]
	if h == nil || h.Done || h.Owner != owner {
		return
	}
	if it := b.items[h.Waiting]; it != nil && it.Status == "pending" {
		b.decide(it, false, by, "", nil)
	}
	b.setLocked(h, "cancelled", ErrorResult("%s", reason))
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
	for {
		h := b.helds[id]
		if h == nil {
			return Held{Done: true, Final: ErrorResult("The call expired.")}
		}
		if h.Done || (h.Waiting != "" && b.items[h.Waiting].Status == "pending") {
			return *h
		}
		b.cond.Wait()
	}
}

// ----------------------------------------------------------------- rules ---

// A named instance lasts at most one server run. "Always" for one of its
// calls lasts only until that instance or its underlying grant is withdrawn.
func (b *boxStore) allowInstance(r *graph.Rule, it *BoxItem) {
	r.ID, r.Created = "i-"+RandID(), time.Now()
	b.temporary[r] = it.Request.OnWithdrawal(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.removeInstanceRule(r)
	})
	b.record("rule added", map[string]any{"rule": r.ID, "by": graph.Redact(r.By), "instance": it.Instance})
}

func (b *boxStore) removeInstanceRule(r *graph.Rule) {
	if stop := b.temporary[r]; stop != nil {
		delete(b.temporary, r)
		stop()
		b.record("rule removed", map[string]any{"rule": r.ID})
	}
}

func (b *boxStore) AddRule(r graph.Rule) (*graph.Rule, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.addRule(r)
}

func (b *boxStore) addRule(r graph.Rule) (*graph.Rule, error) {
	if err := checkRule(&r); err != nil {
		return nil, err
	}
	seq := b.seq["r"] + 1
	r.ID, r.Created, r.Uses, r.Fixed = fmt.Sprintf("r-%d", seq), time.Now(), 0, false
	next := append(slices.Clone(b.rules), &r)
	if err := b.saveRules(next, seq); err != nil {
		return nil, err
	}
	b.seq["r"], b.rules = seq, next
	b.record("rule added", map[string]any{"rule": r.ID, "by": graph.Redact(r.By)})
	cp := r
	return &cp, nil
}

func (b *boxStore) RemoveRule(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for r := range b.temporary {
		if r.ID == id {
			b.removeInstanceRule(r)
			return nil
		}
	}
	for i, r := range b.rules {
		if r.ID == id {
			next := slices.Delete(slices.Clone(b.rules), i, i+1)
			if err := b.saveRules(next, b.seq["r"]); err != nil {
				return err
			}
			b.rules = next
			b.record("rule removed", map[string]any{"rule": id})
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
	out := make([]graph.Rule, 0, len(b.fixed)+len(b.rules)+len(b.temporary))
	for _, rules := range [][]*graph.Rule{b.fixed, b.rules} {
		for _, r := range rules {
			out = append(out, *r)
		}
	}
	for r := range b.temporary {
		out = append(out, *r)
	}
	return out
}

// LoadRules reads rules saved earlier and keeps saving to the same file.
func (b *boxStore) LoadRules(file string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, err := os.ReadFile(file) //nolint:gosec // the rules file the shell's owner named
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var saved struct {
		Next  int           `json:"next"`
		Rules []*graph.Rule `json:"rules"`
	}
	if err == nil {
		if err := json.Unmarshal(raw, &saved); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	var loaded []*graph.Rule
	for _, r := range saved.Rules {
		if r == nil || checkRule(r) != nil {
			return fmt.Errorf("invalid rule in %s", file)
		}
		if r.Decision == "allow" && !r.Manual && (r.Caller == "" || r.Target == "") {
			continue // permissions created before identity binding require renewed consent
		}
		loaded = append(loaded, r)
	}
	// Publish the rules and their destination together, only after validation.
	b.rules, b.rulesFile = loaded, file
	b.seq["r"] = max(0, saved.Next-1)
	return nil
}

func (b *boxStore) saveUses() {
	// Losing a usage counter must not reverse a security decision.
	if b.saveRules(b.rules, b.seq["r"]) != nil {
		b.record("rule usage not saved", map[string]any{})
	}
}

func (b *boxStore) saveRules(rules []*graph.Rule, seq int) error {
	if b.helds == nil {
		return errors.New("the shell has stopped")
	}
	if b.rulesFile == "" {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(b.rulesFile), ".rules-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(map[string]any{"next": seq + 1, "rules": rules})
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), b.rulesFile)
}

// --------------------------------------------------- what the approver sees ---

// The approver sees everything the caller could read; long content is
// only flagged.
const longChars = 100000

func receivedOf(r *mcp.CallToolResult) (*Received, []Flag) {
	rc := &Received{IsError: r.IsError}
	all, _ := json.Marshal(r)
	sum := sha256.Sum256(all)
	rc.Digest = hex.EncodeToString(sum[:])
	text := string(all)
	if len(r.Content) == 1 && r.StructuredContent == nil && len(r.Meta) == 0 {
		if t, ok := r.Content[0].(*mcp.TextContent); ok && len(t.Meta) == 0 && t.Annotations == nil {
			text = t.Text
		}
	}
	rc.Chars = utf8.RuneCountInString(text)
	rc.JSON = json.Valid([]byte(text))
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
		f = append(f, Flag{Code: "instruction", Level: "warn", Text: fmt.Sprintf("This contains text written to instruct an AI assistant (%q). It may try to make the assistant do something you did not ask for. Withhold it, or edit that part out before delivering.", m), Match: m})
	}
	if secretLike.MatchString(full) {
		f = append(f, Flag{Code: "secret", Level: "warn", Text: "This seems to contain a password, key or token. If you deliver it, the assistant can read it."})
	}
	if rc.IsError {
		f = append(f, Flag{Code: "service-error", Level: "info", Text: "The service reported a problem instead of an answer."})
	}
	if n := len(urlLike.FindAllString(full, -1)); n > 0 {
		f = append(f, Flag{Code: "links", Count: n, Level: "info", Text: fmt.Sprintf("Contains %d web link(s). Check where they point before delivering.", n)})
	}
	if n := len(emailLike.FindAllString(full, -1)); n > 0 {
		f = append(f, Flag{Code: "emails", Count: n, Level: "info", Text: fmt.Sprintf("Contains %d email address(es), which is personal data.", n)})
	}
	if rc.Chars > longChars {
		f = append(f, Flag{Code: "long", Count: rc.Chars, Level: "info", Text: fmt.Sprintf("Long: %d characters. The assistant will read it in parts.", rc.Chars)})
	}
	return f
}

func outboxFlags(o *graph.Request) []Flag {
	var f []Flag
	raw, _ := json.Marshal(o.Payload)
	payload := string(raw)
	if o.Secret || secretLike.MatchString(payload) {
		f = append(f, Flag{Code: "sending-secret", Level: "warn", Text: "This would send something that looks like a password, key or token to " + o.Service + "."})
	}
	if n := len(emailLike.FindAllString(payload, -1)); n > 0 {
		f = append(f, Flag{Code: "sending-emails", Count: n, Level: "info", Text: fmt.Sprintf("This shares %d email address(es) with %s.", n, o.Service)})
	}
	if o.Effect == "destructive write" {
		f = append(f, Flag{Code: "destructive", Level: "warn", Text: "This can delete or overwrite data in " + o.Service + ". It may not be possible to undo."})
	}
	return f
}

// ForgetApp is what the boxes keep of an app that starts over (replaced by
// one from elsewhere): what waits for the person is refused, what it made is
// the person's alone from now on, never the new app's, and the rules match
// finds go. The decision log keeps what happened.
func (b *boxStore) ForgetApp(app string, match func(graph.Rule) bool) error {
	if app == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	caller := "app:" + app
	var kept, gone []*graph.Rule
	for _, r := range b.rules {
		if r.Caller == caller || (match != nil && match(*r)) {
			gone = append(gone, r)
		} else {
			kept = append(kept, r)
		}
	}
	if len(gone) != 0 {
		if err := b.saveRules(kept, b.seq["r"]); err != nil {
			return err
		}
		b.rules = kept
		for _, r := range gone {
			b.record("rule removed", map[string]any{"rule": r.ID})
		}
	}
	for r := range b.temporary {
		if r.Caller == caller || (match != nil && match(*r)) {
			b.removeInstanceRule(r)
		}
	}
	// Hold checks h.Done under this same lock. A service replying after
	// replacement therefore cannot publish another item under the old ID.
	stop := func(h *Held) {
		if h != nil && !h.Done {
			b.setLocked(h, "withheld", ErrorResult("The app was replaced. The call was stopped."))
		}
	}
	for _, h := range b.helds {
		if h.scope == caller || h.provider == app {
			stop(h)
		}
	}
	for _, it := range b.items {
		if it.App != app && it.Request.Owner != app {
			continue
		}
		stop(b.helds[it.Call])
		it.App = ""
		if it.Status == "pending" {
			b.decide(it, false, "WebApps", "its app was replaced by one from elsewhere", nil)
		}
	}
	b.cond.Broadcast()
	return nil
}
