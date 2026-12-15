package gates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

type taskPrincipal struct{}

func principal(req mcp.Request) string {
	if x := req.GetExtra(); x != nil && x.TokenInfo != nil && x.TokenInfo.UserID != "" {
		return "mcp:" + x.TokenInfo.UserID
	}
	return "stdio"
}

// Bind held HTTP calls to the original credential. Checking only transport
// authentication misses revocation while the person reviews the outbox.
func (s *Server) bindPrincipal(req *mcp.CallToolRequest, r *graph.Request) {
	r.Caller = principal(req)
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return
	}
	id := req.Extra.TokenInfo.UserID
	credential := req.Extra.Header.Get("Authorization")
	r.Origin = &graph.Origin{CanSend: func() bool {
		if s.mcpAuth == nil {
			return false
		}
		now, ok := s.mcpAuth(&http.Request{Header: http.Header{"Authorization": {credential}}})
		return ok && id != "" && now == id
	}}
}

// extensionMiddleware offers extension content and tasks to the clients
// that requested them.
func (s *Server) extensionMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "tasks/get", "tasks/cancel":
			ctx = context.WithValue(ctx, taskPrincipal{}, principal(req))
		case "tools/call":
			r, ok := req.(*mcp.CallToolRequest)
			if !ok || !hasExt(r.ClientCapabilities(), extTasks) || r.Params.RequestState != "" {
				break
			}
			n := s.g.Node(r.Params.Name)
			if n == nil || n.Name != r.Params.Name || (s.graphTools && graphToolKeys[n.Key()]) {
				break
			}
			external := s.g.External(n)
			if (external && s.canAsk(r)) || (!external && (n.Attach == nil || !n.Attach.Task)) {
				break
			}
			args, err := DecodeArguments(r.Params.Arguments)
			if err != nil {
				return ErrorResult("%s", err), nil
			}
			planned, err := s.g.Plan(n, args)
			if err != nil {
				return ErrorResult("%s: %v", n.Name, err), nil
			}
			if planned == nil {
				break
			}
			if refused := s.enter(r, n, planned); refused != nil {
				return refused, nil
			}
			return s.startTask(r, n, planned)
		case "tools/list":
			res, err := next(ctx, method, req)
			r, ok := req.(*mcp.ListToolsRequest)
			lt, isList := res.(*mcp.ListToolsResult)
			if err != nil || !ok || !isList || hasExt(r.ClientCapabilities(), extUI) {
				return res, err
			}
			out := *lt
			out.Tools = make([]*mcp.Tool, len(lt.Tools))
			for i, t := range lt.Tools {
				if _, has := t.Meta["ui"]; has {
					c := *t
					c.Meta = nil
					t = &c
				}
				out.Tools[i] = t
			}
			return &out, nil
		case "resources/list":
			res, err := next(ctx, method, req)
			r, ok := req.(*mcp.ListResourcesRequest)
			lr, isList := res.(*mcp.ListResourcesResult)
			if err != nil || !ok || !isList {
				return res, err
			}
			ui, skills := hasExt(r.ClientCapabilities(), extUI), hasExt(r.ClientCapabilities(), extSkills)
			out := *lr
			out.Resources = nil
			for _, x := range lr.Resources {
				if (strings.HasPrefix(x.URI, "ui://") && !ui) || (strings.HasPrefix(x.URI, "skill://") && !skills) {
					continue
				}
				out.Resources = append(out.Resources, x)
			}
			return &out, nil
		}
		return next(ctx, method, req)
	}
}

// -------------------------------------------------------------- tasks ---

// Tasks are a view of held calls, for clients that declare the extension.

type taskParams struct {
	mcp.ParamsBase
	TaskID         string         `json:"taskId"`
	InputResponses map[string]any `json:"inputResponses,omitempty"`
}

type taskResult struct {
	mcp.ResultBase
	ResultType     string              `json:"resultType,omitempty"`
	TaskID         string              `json:"taskId"`
	Status         string              `json:"status"`
	StatusMessage  string              `json:"statusMessage,omitempty"`
	CreatedAt      string              `json:"createdAt"`
	LastUpdatedAt  string              `json:"lastUpdatedAt"`
	TTLMs          int                 `json:"ttlMs"`
	PollIntervalMs int                 `json:"pollIntervalMs,omitempty"`
	Result         *mcp.CallToolResult `json:"result,omitempty"`
}

func (s *Server) taskView(id, resultType, owner string) (*taskResult, error) {
	h, ok := s.boxes.Held(id)
	if !ok || h.Owner != owner {
		return nil, fmt.Errorf("unknown task %q", id)
	}
	t := &taskResult{ResultType: resultType, TaskID: h.ID, Status: "working", StatusMessage: h.Node + ": " + h.Stage,
		CreatedAt: h.Created.UTC().Format(time.RFC3339), LastUpdatedAt: h.Updated.UTC().Format(time.RFC3339), TTLMs: int(heldLifetime.Milliseconds()), PollIntervalMs: 1000}
	if h.Done {
		t.Status, t.Result = "completed", s.deliver(h.Final, h.Owner)
	}
	return t, nil
}

// startTask holds a call as a task: a gated call the client cannot be asked
// about, or an internal call on a node that asks to run as a task.
func (s *Server) startTask(req *mcp.CallToolRequest, n *graph.Node, r *graph.Request) (*taskResult, error) {
	s.bindPrincipal(req, r)
	var h *Held
	if s.g.External(n) {
		r.AskedBy = askedBy(req)
		h = s.Start(n, r, "")
	} else {
		h = s.boxes.newHeld(n.Name, r.Caller, r.Caller)
		if s.boxes.set(h, "running", nil) {
			s.boxes.run(h, func() { s.boxes.set(h, "done", s.direct(h.ctx, n, r)) })
		}
	}
	if h.ID == "" {
		return nil, fmt.Errorf("too many pending calls")
	}
	return s.taskView(h.ID, "task", r.Caller)
}

// taskMethod serves tasks/get and tasks/cancel. Cancelling
// declines whatever the call waits on: a caller can always stop its own call,
// never approve it.
func (s *Server) taskMethod(method string, p *taskParams, owner string) (*taskResult, error) {
	if method == "tasks/cancel" {
		s.boxes.cancelCall(p.TaskID, owner, "the caller (cancelled)", "The caller cancelled this call.")
	}
	return s.taskView(p.TaskID, "complete", owner)
}

// ------------------------------------------------------------- skills ---

func skillFiles(s *graph.AttachedSkill) map[string]string {
	files := map[string]string{s.URI("SKILL.md"): fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", s.Name, s.Description, strings.TrimSpace(s.Body))}
	for path, text := range s.Files {
		files[s.URI(path)] = text
	}
	return files
}

type skillEntry struct {
	URI         string            `json:"uri"`
	Frontmatter map[string]string `json:"frontmatter"`
	Resources   []map[string]any  `json:"resources"`
}

type skillsListResult struct {
	mcp.ResultBase
	Skills []skillEntry `json:"skills"`
}

type skillGetParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type skillGetResult struct {
	mcp.ResultBase
	Skill skillEntry `json:"skill"`
}

func (s *Server) skillEntries() []skillEntry {
	out := []skillEntry{}
	for _, n := range s.g.Snapshot() {
		if n.Attach == nil || n.Attach.Skill == nil {
			continue
		}
		files := skillFiles(n.Attach.Skill)
		manifest := make([]map[string]any, 0, len(files))
		for _, u := range slices.Sorted(maps.Keys(files)) {
			sum := sha256.Sum256([]byte(files[u]))
			manifest = append(manifest, map[string]any{"uri": u, "digest": "sha256:" + hex.EncodeToString(sum[:]), "size": len(files[u])})
		}
		s := n.Attach.Skill
		out = append(out, skillEntry{URI: s.URI("SKILL.md"),
			Frontmatter: map[string]string{"name": s.Name, "description": s.Description}, Resources: manifest})
	}
	return out
}

func (s *Server) skillsList(_ context.Context, _ *mcp.ServerSession, _ *mcp.ParamsBase) (*skillsListResult, error) {
	return &skillsListResult{Skills: s.skillEntries()}, nil
}

func (s *Server) skillsGet(_ context.Context, _ *mcp.ServerSession, p *skillGetParams) (*skillGetResult, error) {
	for _, s := range s.skillEntries() {
		if s.URI == p.URI {
			return &skillGetResult{Skill: s}, nil
		}
	}
	return nil, fmt.Errorf("unknown skill %q", p.URI)
}
