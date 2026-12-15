package gates

// One pipeline for every call that leaves the system:
//
//	plan → Outbox → send → Inbox → deliver
//
// The call is held while it moves; what the caller gets meanwhile is a view
// of the held call, chosen by what the client declared:
//
//   - elicitation: asked in its own UI (the outbox; the inbox too with
//     -ask-in-client both), through input_required, and each answer
//     continues the call
//   - the Tasks extension: a task, polled with tasks/get
//   - anything else: the result as soon as it is delivered, or a status with
//     an id to follow with graph_result
//
// Calls that stay inside (opening nodes, internal zones) skip the gates.

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

// run is what calling a node does, for every client.
func (s *Server) run(req *mcp.CallToolRequest, n *graph.Node, args map[string]any) *mcp.CallToolResult {
	if st := req.Params.RequestState; st != "" {
		return s.answer(req, n, args, st)
	}
	res, h, _ := s.Dispatch(req, n, args, nil, "")
	if h == nil {
		return res
	}
	return s.view(req, n, args, h.ID)
}

// Dispatch plans a call and sends it: at once when it stays inside, else
// held in the gates (the held call). o names the app's turn that made it;
// outboxBy, when set, approves its outbox up front. The last result is the
// display copy of the arguments, with private service fields removed.
func (s *Server) Dispatch(req *mcp.CallToolRequest, n *graph.Node, args map[string]any, o *graph.Origin, outboxBy string) (*mcp.CallToolResult, *Held, map[string]any) {
	if n == nil {
		return ErrorResult("Tool unavailable"), nil, nil
	}
	r, err := s.g.Plan(n, args)
	switch {
	case err != nil:
		return ErrorResult("%s: %v", n.Name, err), nil, nil
	case r == nil:
		visible, _ := graph.Redact(args).(map[string]any)
		return s.revealed(n, s.g.Children(n)), nil, visible
	case req.Params.Name == "graph_call" && r.Effect != "read":
		return ErrorResult("%s may change data. Use graph_run or call it directly.", n.Name), nil, nil
	}
	if refused := s.enter(req, n, r); refused != nil {
		return refused, nil, r.Arguments
	}
	r.AskedBy = askedBy(req)
	if o == nil {
		s.bindPrincipal(req, r)
	} else {
		r.Origin, r.AutoInbox = o, true
		r.AskedBy = o.App + " (" + o.Folder + ")"
	}
	// An operator's internal zone never exempts an app from its gates.
	if o == nil && !s.g.External(n) {
		return s.direct(context.Background(), n, r), nil, r.Arguments
	}
	h := s.Start(n, r, outboxBy)
	if h.ID == "" {
		return h.Final, nil, r.Arguments
	}
	return nil, h, r.Arguments
}

// editOutbox puts a person's arguments in place of those of a call waiting
// in the outbox, planned anew, so that what they approve is what is sent.
func (s *Server) editOutbox(cur BoxItem, args map[string]any) (*graph.Request, error) {
	old := cur.Request
	if cur.Box != "outbox" || cur.Status != "pending" || old.Discover || !old.Current() {
		return nil, errors.New("the original call is no longer pending or cannot be edited")
	}
	r, err := s.g.Plan(s.g.Node(cur.Node), args)
	if err != nil {
		return nil, err
	}
	if r != nil {
		r.Origin = old.Origin
		r.BindCaller()
	}
	if r == nil || r.Target != old.Target || !old.Current() {
		return nil, errors.New("the service changed")
	}
	r.AskedBy, r.Caller, r.Chain, r.AutoInbox = old.AskedBy, old.Caller, old.Chain, old.AutoInbox
	return r, nil
}

// direct sends without gates (internal traffic).
func (s *Server) direct(ctx context.Context, n *graph.Node, r *graph.Request) *mcp.CallToolResult {
	res, commit := s.send(ctx, n, r)
	if commit != nil {
		if err := commit(); err != nil {
			return ErrorResult("No tools added: %v", err)
		}
		return s.revealed(n, s.g.Children(n))
	}
	return res
}

// Start holds a call and moves it through the gates in the background.
// outboxBy, when set, approves the outbox up front (operator configuration).
func (s *Server) Start(n *graph.Node, r *graph.Request, outboxBy string) *Held {
	r.BindCaller()
	r.Caller = cmp.Or(r.Caller, "operator")
	owner := r.Caller
	if o := r.Origin; o != nil {
		if o.App != "" {
			r.Caller = "app:" + o.App
		} else {
			r.Caller = cmp.Or(o.Turn, r.Caller)
		}
		owner = cmp.Or(o.Turn, r.Caller)
	}
	h := s.boxes.newHeldFor(n.Name, owner, r.Caller, r.Owner)
	if h.ID == "" {
		return h
	}
	// Also check discoveries and operator calls, which need no app-turn
	// callback. A withdrawal between planning and Start invalidates them.
	if !r.Current() {
		s.boxes.set(h, "cancelled", ErrorResult("The tool or its permission changed. Nothing was sent."))
		return h
	}
	ob := s.boxes.Hold(h, "waiting in the outbox; nothing has been sent", "outbox", r, nil, nil)
	if ob == nil {
		return h
	}
	if outboxBy != "" && !ob.Borrowed {
		_, _ = s.boxes.Decide(ob.ID, true, outboxBy, "", nil)
	}
	s.boxes.run(h, func() { s.pipeline(h, n, r, ob.ID) })
	return h
}

func (s *Server) pipeline(h *Held, n *graph.Node, r *graph.Request, ob string) {
	// Withdraw pending cards as well as calls already at the service.
	stop := r.OnWithdrawal(func() {
		s.boxes.cancelCall(h.ID, h.Owner, "WebApps", "The connector or its permission changed.")
	})
	defer stop()
	if ok, _ := s.boxes.Wait(ob); !ok {
		it, _ := s.boxes.Get(ob)
		s.boxes.set(h, "declined in the outbox",
			ErrorResult("%s: the request was declined in the outbox (%s, by %s); nothing was sent.", n.Name, ob, it.DecidedBy))
		return
	}
	// What the person approved is what goes: their arguments, where they
	// gave new ones (editOutbox).
	if it, ok := s.boxes.Get(ob); ok && it.Request != nil {
		r = it.Request
	}
	if !r.Current() {
		s.boxes.set(h, "cancelled", ErrorResult("The tool or its permission changed. Nothing was sent."))
		return
	}
	if !s.boxes.sending(h, ob) {
		return
	}
	res, commit := s.send(h.ctx, n, r)
	if h.ctx.Err() != nil {
		return
	}
	if !r.Current() {
		s.boxes.set(h, "withheld", ErrorResult("The tool or its permission changed. The answer was withheld."))
		return
	}
	ib := s.boxes.Hold(h, "answered; waiting in the inbox", "inbox", r, res, commit)
	if ib == nil {
		return
	}
	ok, out := s.boxes.Wait(ib.ID)
	if !ok {
		s.boxes.set(h, "withheld in the inbox",
			ErrorResult("%s: the request was sent, but its answer was withheld in the inbox (%s).", n.Name, ib.ID))
		return
	}
	if !r.Discover && !r.Current() {
		s.boxes.set(h, "withheld", ErrorResult("The tool or its permission changed. The answer was withheld."))
		return
	}
	s.boxes.set(h, "delivered", out)
}

// send transmits a planned request and renders what came back. For a
// discovery the result lists what was found, and commit adds it to the graph.
func (s *Server) send(ctx context.Context, n *graph.Node, r *graph.Request) (*mcp.CallToolResult, func() error) {
	out, err := r.SendContext(ctx)
	if err != nil {
		return ErrorResult("%s failed: %v", n.Name, err), nil
	}
	if !r.Discover {
		return s.render(n, out), nil
	}
	found, err := r.Found(out)
	if err != nil {
		return ErrorResult("%s failed: %v", n.Name, err), nil
	}
	return foundResult(n, found), func() error { return s.g.Commit(n, found) }
}

// view is what the caller gets while a held call moves on.
func (s *Server) view(req *mcp.CallToolRequest, n *graph.Node, args map[string]any, id string) *mcp.CallToolResult {
	h := s.boxes.Settle(id)
	if h.Done {
		return h.Final
	}
	it, ok := s.boxes.Get(h.Waiting)
	if !ok || h.Owner != principal(req) {
		return ErrorResult("That call is no longer available.")
	}
	if !s.canAsk(req) || (it.Box == "inbox" && s.askIn != "both") {
		return s.heldResult(h)
	}
	var msg string
	if it.Box == "outbox" {
		msg = fmt.Sprintf("Outbox %s: send this request?%s\n\n%s", it.ID, flagText(it.Flags), it.Request.Text())
	} else {
		msg = fmt.Sprintf("Inbox %s: %s answered. Deliver this to the caller?%s\n\n%s", it.ID, n.Name, flagText(it.Flags), it.Content.Text)
	}
	return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{it.Box: &mcp.ElicitParams{Mode: "form", Message: msg,
		RequestedSchema: map[string]any{"type": "object",
			"properties": map[string]any{"approve": map[string]any{"type": "boolean", "title": "Approve"}},
			"required":   []string{"approve"}}}},
		RequestState: s.stateFor(h.ID, it.ID, n, args)}
}

// answer continues a call with the user's answer from the client's UI.
func (s *Server) answer(req *mcp.CallToolRequest, n *graph.Node, args map[string]any, state string) *mcp.CallToolResult {
	hid, iid, ok := s.readState(state, n, args)
	h, found := s.boxes.Held(hid)
	if !ok || !found || h.Owner != principal(req) {
		return ErrorResult("%s: the approval did not match this call; nothing was sent.", n.Name)
	}
	it, _ := s.boxes.Get(iid)
	r, _ := req.Params.InputResponses[it.Box].(*mcp.ElicitResult)
	// Only an answer given in the form decides. Declining or cancelling the
	// question (which a client without a person present may do on its own)
	// leaves the item to the approvers, and the call stays held.
	if r != nil && r.Action == "accept" {
		by := "user, in " + askedBy(req)
		if _, err := s.boxes.Decide(iid, r.Content["approve"] == true, by, "", nil); err != nil {
			// A newly added denial leaves the call pending. Do not ask the
			// same question again. A decision made elsewhere still stands.
			if current, ok := s.boxes.Get(iid); ok && current.Status == "pending" {
				return s.heldResult(h)
			}
		}
		return s.view(req, n, args, hid)
	}
	return s.heldResult(h)
}

func (s *Server) canAsk(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	return s.askIn != "none" && caps != nil && caps.Elicitation != nil
}

func (s *Server) heldResult(h Held) *mcp.CallToolResult {
	follow := fmt.Sprintf("Follow it with graph_result {\"id\": %q}.", h.ID)
	if !s.graphTools {
		follow = "An approver decides through the approvals API."
	}
	return TextResult(fmt.Sprintf("Held as %s: %s. Nothing reaches you until an approver decides. %s", h.ID, h.Stage, follow))
}

// enter extends the call chain with this call, refusing a loop or a chain
// that is too deep.
func (s *Server) enter(req *mcp.CallToolRequest, n *graph.Node, r *graph.Request) *mcp.CallToolResult {
	self := s.instance + "/" + n.Name
	r.Chain = append(chainOf(req), self)
	if slices.Contains(r.Chain[:len(r.Chain)-1], self) {
		return ErrorResult("%s: refused; this call came back through its own chain and would loop.", n.Name)
	}
	if len(r.Chain) > graph.MaxDepth {
		return ErrorResult("%s: refused; the chain of calls is %d deep (at most %d).", n.Name, len(r.Chain), graph.MaxDepth)
	}
	return nil
}

// chainOf reads the chain an incoming call is part of.
func chainOf(req *mcp.CallToolRequest) []string {
	var out []string
	if raw, ok := req.Params.Meta[graph.ChainMeta].([]any); ok {
		for _, x := range raw {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func askedBy(req *mcp.CallToolRequest) string {
	if ci := req.ClientInfo(); ci != nil {
		if ci.Title != "" {
			return ci.Title
		}
		return ci.Name
	}
	return ""
}

// StartDiscoveries runs the discoveries the graph file configures. Sending
// them is the operator's choice, so the outbox is approved up front; what
// they find (names, descriptions and schemas written elsewhere) waits in the
// inbox like any other answer, unless the source is internal.
func (s *Server) StartDiscoveries(ctx context.Context) {
	for _, n := range s.g.Snapshot() {
		if ctx.Err() != nil {
			return
		}
		if s.g.AppOf(n) != "" || n.Behind == nil || len(n.Behind.Discover) == 0 {
			continue
		}
		r, err := s.g.Plan(n, nil)
		if err != nil || r == nil {
			continue
		}
		if !s.g.External(n) {
			s.direct(ctx, n, r)
			continue
		}
		r.AskedBy = "graph file (at startup)"
		s.Start(n, r, "graph file (at startup)")
	}
}

// foundResult lists discovered tools in full: this is what an approver
// reviews before any of them becomes visible.
func foundResult(n *graph.Node, found []graph.Discovered) *mcp.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "Tools from %s (%d):\n", n.Name, len(found))
	list := make([]map[string]any, 0, len(found))
	for _, d := range found {
		props, _ := d.Node.InputSchema["properties"].(map[string]any)
		params := slices.Sorted(maps.Keys(props))
		fmt.Fprintf(&b, "\n%s(%s)\n%s\n", d.Name, strings.Join(params, ", "), d.Node.Description)
		list = append(list, map[string]any{"name": d.Name, "definition": d.Node, "client": n.Behind.Client})
	}
	res := TextResult(b.String())
	res.StructuredContent = map[string]any{"tools": list}
	return res
}

func flagText(f []Flag) string {
	var b strings.Builder
	for _, x := range f {
		fmt.Fprintf(&b, "\n! %s", x.Text)
	}
	return b.String()
}

// Sign the full call, but return only its IDs and the signature. Private
// arguments must not reappear in an approver's continuation token.
func (s *Server) stateFor(call, item string, n *graph.Node, args map[string]any) string {
	mac := hmac.New(sha256.New, s.key)
	if json.NewEncoder(mac).Encode([]any{call, item, n.Name, args}) != nil {
		return ""
	}
	return call + "." + item + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) readState(state string, n *graph.Node, args map[string]any) (call, item string, ok bool) {
	call, tail, _ := strings.Cut(state, ".")
	item, _, signed := strings.Cut(tail, ".")
	if !signed || !hmac.Equal([]byte(s.stateFor(call, item, n, args)), []byte(state)) {
		return "", "", false
	}
	return call, item, true
}
