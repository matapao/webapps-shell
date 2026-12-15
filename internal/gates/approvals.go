package gates

// The approvers' side: an HTTP API (this build has no page). Approvers are a
// person, or a reviewing process the operator runs; never the caller. None
// of this is an MCP tool, prompt or resource, and all of it needs the
// approver token and a local connection.

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/matapao/webapps-shell/internal/graph"
)

// ------------------------------------------------------ approvals (HTTP) ---

// LocalOnly reports whether the request came over a loopback connection and,
// when a page sent it, from a page of this computer's; if not, it has refused it.
func LocalOnly(w http.ResponseWriter, r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		http.Error(w, "approvals are local only", http.StatusForbidden)
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && !localOrigin(o) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return false
	}
	return true
}

// localOrigin: a page of this computer's, http://127.0.0.1, localhost or a
// name under it on any port, and nothing that only begins like one.
func localOrigin(o string) bool {
	u, err := url.Parse(o)
	if err != nil || u.Scheme != "http" {
		return false
	}
	_, ok := LocalName(u.Hostname())
	return ok
}

// LocalName says whether h names this computer: 127.0.0.1, localhost or ::1
// (sub ""), or a name under localhost (sub is that name, e.g. an app's id).
func LocalName(h string) (sub string, ok bool) {
	h = strings.ToLower(h)
	switch h {
	case "127.0.0.1", "localhost", "::1":
		return "", true
	}
	sub, ok = strings.CutSuffix(h, ".localhost")
	return sub, ok && sub != ""
}

// Bearer is the token a request carries: its Authorization, or ?token=.
func Bearer(r *http.Request) string {
	if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); tok != "" {
		return tok
	}
	return r.URL.Query().Get("token")
}

// Approver says who the request is from, when it is an approver's: local,
// and known to callers ("" for the person, or the app it names). If not, it
// has refused it; with no callers set, no one approves.
func (s *Server) Approver(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !LocalOnly(w, r) {
		return "", false
	}
	if s.callers == nil {
		http.Error(w, "approver token required", http.StatusUnauthorized)
		return "", false
	}
	app, ok := s.callers(r)
	if !ok {
		http.Error(w, "approver token required", http.StatusUnauthorized)
		return "", false
	}
	return app, true
}

// Sees says whether who ("" the person) may see what is app's: the person
// all, an app its own.
func Sees(who, app string) bool { return who == "" || who == app }

// person is the approver's check for what only the person decides: rules
// that hold for every call. An app is refused (the shell serves an app's
// origin no rules at all; this holds whoever serves the gates).
func (s *Server) person(w http.ResponseWriter, r *http.Request) bool {
	app, ok := s.Approver(w, r)
	if ok && app != "" {
		WriteJSON(w, 403, map[string]any{"error": "only the person decides the rules"})
		return false
	}
	return ok
}

// WriteJSON answers with v as JSON.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type decision struct {
	Digest string  `json:"digest"`
	By     string  `json:"by"`
	Note   string  `json:"note"`
	Text   *string `json:"text"`  // inbox: deliver this instead
	Scope  string  `json:"scope"` // always: identical | tool | tool-reads
	// Arguments: outbox, approve only: send the call with these instead.
	Arguments map[string]any `json:"arguments"`
}

func (d *decision) who() string {
	if d.By == "" {
		return "approver"
	}
	return d.By
}

func (s *Server) approvalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /boxes", func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.Approver(w, r)
		if !ok {
			return
		}
		WriteJSON(w, 200, s.boxes.List(r.URL.Query().Get("all") == "", app))
	})
	mux.HandleFunc("GET /boxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if it, _, ok := s.item(w, r); ok {
			WriteJSON(w, 200, it)
		}
	})
	decide := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			cur, who, ok := s.item(w, r)
			if !ok {
				return
			}
			var d decision
			if !decodeCommand(w, r, &d) || (d.Arguments != nil && (action != "approve" || cur.Box != "outbox")) || (d.Text != nil && action != "approve") {
				WriteJSON(w, 400, map[string]any{"error": "invalid decision"})
				return
			}
			// Older clients send a display label. Only the authenticated
			// caller determines attribution. Free text belongs in the note.
			d.By = "approver"
			if who != "" {
				d.By = "app " + who
			}
			id := cur.ID
			var rule *graph.Rule
			if action != "reject" && (action == "always" || cur.Request.Discover) && !cur.Request.Current() {
				WriteJSON(w, 409, map[string]any{"error": "the original permission or tool changed"})
				return
			}
			if action == "always" {
				if who != "" && cur.Request.Owner != who {
					WriteJSON(w, 403, map[string]any{"error": "only the person can allow a borrowed tool"})
					return
				}
				rule = &graph.Rule{Box: cur.Box, Node: cur.Node, Client: cur.Request.Client, Caller: cur.Request.Caller, Target: cur.Request.Target, Decision: "allow", By: d.who(), Note: d.Note, Service: cur.Request.Service, Summary: cur.Request.Summary}
				switch d.Scope {
				case "identical":
					rule.Digest = cur.Request.Digest
					if cur.Content != nil {
						rule.Answer = cur.Content.Digest // this exact answer; a changed answer asks again
					}
				case "tool-reads":
					rule.Effect = "read"
				case "tool":
				default:
					WriteJSON(w, 400, map[string]any{"error": "scope must be identical, tool or tool-reads"})
					return
				}
			}
			var replacement *graph.Request
			var err error
			if d.Arguments != nil {
				replacement, err = s.editOutbox(cur, d.Arguments)
				if err != nil {
					WriteJSON(w, 409, map[string]any{"error": err.Error()})
					return
				}
			}
			it, err := s.boxes.resolve(id, action != "reject", d, replacement, rule)
			if err != nil {
				WriteJSON(w, 409, map[string]any{"error": err.Error()})
				return
			}
			WriteJSON(w, 200, it)
		}
	}
	mux.HandleFunc("POST /boxes/{id}/approve", decide("approve"))
	mux.HandleFunc("POST /boxes/{id}/reject", decide("reject"))
	mux.HandleFunc("POST /boxes/{id}/always", decide("always"))
	mux.HandleFunc("GET /rules", func(w http.ResponseWriter, r *http.Request) {
		if s.person(w, r) {
			WriteJSON(w, 200, s.boxes.Rules())
		}
	})
	mux.HandleFunc("POST /rules", func(w http.ResponseWriter, r *http.Request) {
		if !s.person(w, r) {
			return
		}
		var rule graph.Rule
		if !decodeCommand(w, r, &rule) {
			WriteJSON(w, 400, map[string]any{"error": "invalid rule"})
			return
		}
		if n := s.g.Node(rule.Node); n != nil && rule.Service == "" {
			rule.Summary = n.Summary()
			if n.Behind != nil {
				if c := s.g.Client(n.Behind.Client); c != nil {
					rule.Service = c.Service()
				}
			}
		} else if c := s.g.Client(rule.Client); c != nil && rule.Service == "" {
			rule.Service = c.Service()
		}
		rule.Manual, rule.By = true, "approver"
		got, err := s.boxes.AddRule(rule)
		if err != nil {
			WriteJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		WriteJSON(w, 200, got)
	})
	mux.HandleFunc("DELETE /rules/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !s.person(w, r) {
			return
		}
		if err := s.boxes.RemoveRule(r.PathValue("id")); err != nil {
			WriteJSON(w, 409, map[string]any{"error": err.Error()})
			return
		}
		WriteJSON(w, 200, map[string]any{"removed": r.PathValue("id")})
	})
}

// DecodeSettlement requires an explicit answer, including for a negative
// one. Use the same size, object and duplicate-field checks as approvals.
func DecodeSettlement(w http.ResponseWriter, r *http.Request) (arrived, ok bool) {
	var body struct {
		Arrived *bool `json:"arrived"`
	}
	if !decodeCommand(w, r, &body) || body.Arrived == nil {
		return false, false
	}
	return *body.Arrived, true
}

// item is the box item the request names, and who asks ("" the person),
// when they may see it: the person any, an app its own; if not, it has
// refused it.
func (s *Server) item(w http.ResponseWriter, r *http.Request) (BoxItem, string, bool) {
	app, ok := s.Approver(w, r)
	if !ok {
		return BoxItem{}, "", false
	}
	it, found := s.boxes.Get(r.PathValue("id"))
	if !found || !Sees(app, it.App) {
		WriteJSON(w, 404, map[string]any{"error": "no such item"})
		return BoxItem{}, "", false
	}
	return it, app, true
}

// ItemOf is the box item id, when who ("" the person) may see it.
func (s *Server) ItemOf(id, who string) (BoxItem, bool) {
	it, ok := s.boxes.Get(id)
	return it, ok && Sees(who, it.App)
}

// An incomplete edit must never turn into an approval of the original.
// Require one object, unique keys and non-null command fields.
func decodeCommand(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[strings.ToLower(name)] {
			return false
		}
		seen[strings.ToLower(name)] = true
		var v json.RawMessage
		if dec.Decode(&v) != nil || string(v) == "null" {
			return false
		}
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(new(any)) == io.EOF
}
