package shell

// Offers: what an app offers agents (app.json "offers"), as tools of the
// graph, each in MCP's own words (name, title, description, input and output
// schemas, annotations) and, when it has one, a view of MCP Apps. They are the
// app's own: its turns use them, and another app only as the person lets it
// (appMeta.Shares). A read is answered from the app's document; anything
// else by its page, open here or on a device, which imports
// /.webapps/offers.js and says what it does. With no page open, the agent is
// told to open the app.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

const (
	offersPath   = "/.webapps/offers"    // a page's stream of calls, and its answers
	offersModule = "/.webapps/offers.js" // its client, which the page imports
)

// Offer is one tool an app offers.
type Offer struct {
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema,omitempty"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
	// Read: a JSON pointer into the app's document ("" the whole of it).
	// The tool only reads, and is answered while no page is open.
	Read *string `json:"read,omitempty"`
	// View: one HTML file of the app's, shown with the tool's result where
	// MCP Apps views are (text/html;profile=mcp-app).
	View string `json:"view,omitempty"`
}

var offerName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// checkOffers is readApp's check of an app's offers.
func checkOffers(offers map[string]*Offer) error {
	for name, o := range offers {
		switch {
		case !offerName.MatchString(name):
			return fmt.Errorf("app.json: offer %q must be lowercase letters, digits and _", name)
		case o == nil || strings.TrimSpace(o.Description) == "":
			return fmt.Errorf("app.json: offer %s needs a description", name)
		case o.Read != nil && *o.Read != "" && !strings.HasPrefix(*o.Read, "/"):
			return fmt.Errorf("app.json: offer %s reads %q: a JSON pointer begins with /", name, *o.Read)
		case o.View != "" && (!filepath.IsLocal(o.View) || !strings.HasSuffix(o.View, ".html")):
			return fmt.Errorf("app.json: offer %s's view must be one of its own .html files", name)
		}
	}
	return nil
}

// offerClient is the graph's client for an app's offers.
func offerClient(app string) string { return app + ".page" }

// offerNode is an offer's name in the graph: the app's, then its own.
func offerNode(app, name string) string { return graph.Canon(app + " " + name) }

// placeOffers puts the app's offers in the graph, in place of what it
// offered before.
func (s *shell) placeOffers(app AppInfo) error {
	client := offerClient(app.ID)
	s.g.RemoveClient(client)
	if len(app.Offers) == 0 {
		s.remote.resyncChats()
		return nil
	}
	c := &graph.Client{Name: client, Kind: "page", Title: app.Name, Literal: true}
	c.SetAnswer(func(ctx context.Context, p map[string]any) (*graph.Outcome, error) {
		if ptr, ok := p["read"].(string); ok {
			return s.readOffer(app.ID, ptr)
		}
		return s.answering.ask(ctx, app.ID, app.Name, p)
	})
	if err := s.g.PutClient(c); err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(app.Offers))
	for _, name := range names {
		o := app.Offers[name]
		call := map[string]string{"offer": name}
		ann := map[string]any{"openWorldHint": false} // the app's own page, here
		maps.Copy(ann, o.Annotations)
		if o.Read != nil {
			call["read"] = *o.Read
			ann["readOnlyHint"] = true
		}
		raw, _ := json.Marshal(call)
		in := o.InputSchema
		if in == nil {
			in = map[string]any{"type": "object"}
		}
		n := &graph.Node{Title: o.Title, Description: o.Description, InputSchema: in, OutputSchema: o.OutputSchema,
			Annotations: ann, Behind: &graph.Behind{Client: client, Call: raw}}
		// What only reads the app's own document stays inside; anything
		// else its page does passes the outbox, as any call that does.
		if o.Read != nil {
			n.Zone = "internal"
		}
		if o.View != "" && !s.changed(app.ID, o.View) {
			b, err := os.ReadFile(filepath.Join(appDir(s.data, app.ID), o.View))
			if err == nil {
				n.Attach = &graph.Attach{UI: &graph.AttachedUI{Title: cmpOr(o.Title, name), HTML: string(b)}}
			}
		}
		if _, err := s.g.PutNode(offerNode(app.ID, name), n, "app:"+app.ID); err != nil {
			return err
		}
	}
	s.remote.resyncChats()
	return nil
}

// readOffer answers a read from the app's document.
func (s *shell) readOffer(app, ptr string) (*graph.Outcome, error) {
	st := s.state(app)
	if st == nil {
		return nil, errNotFound
	}
	b, _, err := st.read()
	if err != nil {
		return nil, err
	}
	var doc any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
	}
	v, ok := pointAt(doc, ptr)
	if !ok {
		return &graph.Outcome{Text: "null"}, nil
	}
	text, _ := json.Marshal(v)
	out := &graph.Outcome{Text: string(text)}
	if m, isObj := v.(map[string]any); isObj {
		out.Data = m
	}
	return out, nil
}

// pointAt is what a JSON pointer (RFC 6901) points at in doc.
func pointAt(doc any, ptr string) (any, bool) {
	if ptr == "" {
		return doc, true
	}
	for _, tok := range strings.Split(ptr, "/")[1:] {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch v := doc.(type) {
		case map[string]any:
			next, ok := v[tok]
			if !ok {
				return nil, false
			}
			doc = next
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			doc = v[i]
		default:
			return nil, false
		}
	}
	return doc, true
}

// --------------------------------------------------------- open pages ---

// offerHub is the apps' open pages that do what their apps offer, and the
// calls each was given and hasn't answered yet.
type offerHub struct {
	mu    sync.Mutex
	pages map[string][]*offerPage // by app, the newest last
	calls map[string]*offerCall
}

type offerPage struct {
	out  chan map[string]any
	gone chan struct{}
}

type offerCall struct {
	app    string
	answer chan pageReply
}

type pageReply struct {
	ID     string `json:"id"`
	Result any    `json:"result"`
	Error  string `json:"error"`
}

func (h *offerHub) join(app string) *offerPage {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pages == nil {
		h.pages, h.calls = map[string][]*offerPage{}, map[string]*offerCall{}
	}
	p := &offerPage{out: make(chan map[string]any, 16), gone: make(chan struct{})}
	h.pages[app] = append(h.pages[app], p)
	return p
}

func (h *offerHub) leave(app string, p *offerPage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pages[app] = slices.DeleteFunc(h.pages[app], func(q *offerPage) bool { return q == p })
	close(p.gone)
}

// open says whether a page of the app does what it offers now.
func (h *offerHub) open(app string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pages[app]) > 0
}

// ask gives the call to the app's newest open page and waits for its answer.
func (h *offerHub) ask(ctx context.Context, app, name string, p map[string]any) (*graph.Outcome, error) {
	h.mu.Lock()
	pages := h.pages[app]
	if len(pages) == 0 {
		h.mu.Unlock()
		return nil, fmt.Errorf("%s does this on its page: open %s in WebApps, then ask again", name, name)
	}
	page := pages[len(pages)-1]
	id := randID()
	c := &offerCall{app: app, answer: make(chan pageReply, 1)}
	h.calls[id] = c
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.calls, id)
		h.mu.Unlock()
	}()
	msg := map[string]any{"id": id, "offer": p["offer"], "arguments": p["arguments"]}
	select {
	case page.out <- msg:
	case <-page.gone:
		return nil, fmt.Errorf("%s's page closed before it was asked", name)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case r := <-c.answer:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		out := &graph.Outcome{Data: r.Result}
		if t, ok := r.Result.(string); ok {
			out.Text, out.Data = t, nil
		} else {
			b, _ := json.Marshal(r.Result)
			out.Text = string(b)
			if _, isObj := r.Result.(map[string]any); !isObj {
				out.Data = nil
			}
		}
		return out, nil
	case <-page.gone:
		return nil, fmt.Errorf("%s's page closed before it answered", name)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// reply is a page's answer to a call it was given.
func (h *offerHub) reply(app string, r pageReply) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.calls[r.ID]
	if c == nil || c.app != app {
		return false
	}
	select {
	case c.answer <- r:
	default:
	}
	return true
}

// fromOwnPage says whether a request comes from a page of the origin it is
// asked at: a browser says so, as it does for every request.
func fromOwnPage(r *http.Request) bool { return r.Header.Get("Sec-Fetch-Site") == "same-origin" }

// offersStream gives an app's open page the calls it is to answer.
func (s *shell) offersStream(w http.ResponseWriter, r *http.Request) {
	app, _ := s.origin(r)
	if app == "" || !fromOwnPage(r) {
		http.NotFound(w, r)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no stream here", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	page := s.answering.join(app)
	defer s.answering.leave(app, page)
	_, _ = fmt.Fprint(w, ": open\n\n")
	fl.Flush()
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			_, _ = fmt.Fprint(w, ": still\n\n")
		case m := <-page.out:
			b, _ := json.Marshal(m)
			_, _ = fmt.Fprintf(w, "event: call\ndata: %s\n\n", b)
		}
		fl.Flush()
	}
}

// offersAnswer takes an app's page's answer to a call.
func (s *shell) offersAnswer(w http.ResponseWriter, r *http.Request) {
	app, _ := s.origin(r)
	if app == "" || !fromOwnPage(r) {
		http.NotFound(w, r)
		return
	}
	var reply pageReply
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&reply); err != nil {
		writeJSON(w, 400, map[string]any{"error": "the answer must be JSON: " + err.Error()})
		return
	}
	if !s.answering.reply(app, reply) {
		writeJSON(w, 404, map[string]any{"error": "no such call"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pageModule serves a client the shell's page has for any app's page.
func pageModule(file string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := pageFiles.ReadFile("page/js/" + file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	}
}

// ------------------------------------------------------- what's shared ---

// offerOwner is the app whose offers client is the graph's client of that
// name: one placeOffers made, of the page kind, and not a connection or a
// service the app reaches that is named so.
func (s *shell) offerOwner(client string) (string, bool) {
	owner, ok := strings.CutSuffix(client, ".page")
	if !ok || owner == "" {
		return "", false
	}
	c := s.g.Client(client)
	return owner, c != nil && c.Kind == "page"
}

// offeredBy says whether n is something an app offers.
func (s *shell) offeredBy(n *graph.Node) (string, bool) { return s.offerOwner(s.g.ClientOf(n)) }

// sharesOffers says whether the person lets app use what owner offers.
func (s *shell) sharesOffers(client, app string) bool {
	owner, ok := s.offerOwner(client)
	return ok && app != "" && slices.Contains(metaOf(s.data, owner).Shares, app)
}

// offered is each app's offers, by its id, as people read them.
func (s *shell) offered() map[string][]string {
	out := map[string][]string{}
	for _, app := range s.Apps() {
		names := slices.Sorted(maps.Keys(app.Offers))
		for _, name := range names {
			out[app.ID] = append(out[app.ID], cmpOr(app.Offers[name].Title, name))
		}
	}
	return out
}

func (s *shell) offerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+offersPath, s.offersStream)
	mux.HandleFunc("POST "+offersPath, s.offersAnswer)
	mux.HandleFunc("GET "+offersModule, pageModule("offers.js"))
	// A view the person's page shows calls a tool its own app offers, and no
	// other app's: through the gates, as the person's own agent's calls go.
	mux.HandleFunc("POST /shell/offers/call", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			View      string         `json:"view"` // the tool whose result the view came with
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		var viewApp, app string
		var ok bool
		if v := s.g.Node(body.View); v != nil {
			viewApp, _ = s.offeredBy(v)
		}
		n := s.g.Node(body.Name)
		if n != nil {
			app, ok = s.offeredBy(n)
		}
		if !ok || viewApp == "" || app != viewApp {
			writeJSON(w, 404, map[string]any{"error": "the view's app offers no " + body.Name})
			return
		}
		req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: n.Name}}
		res, held := s.srv.Dispatch(req, n, body.Arguments, &graph.Origin{App: "shell", Folder: "a view"}, "") //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		if held != nil {
			res = textResult("This waits for your OK in WebApps. It goes once you approve it.")
		}
		writeJSON(w, 200, s.srv.Deliver(res))
	})))
	// The other apps the person lets use what the app offers.
	mux.HandleFunc("POST /shell/apps/{id}/shares", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := s.installed(id); !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		var body struct {
			Apps []string `json:"apps"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		shares := []string{}
		for _, a := range body.Apps {
			if _, ok := s.installed(a); ok && a != id && !slices.Contains(shares, a) {
				shares = append(shares, a)
			}
		}
		sort.Strings(shares)
		if err := setMeta(s.data, id, func(m *appMeta) { m.Shares = shares }); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"shares": shares})
	})))
}
