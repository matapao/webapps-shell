package shell

import (
	"errors"
	"io"
	"net/http"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/jsonutil"
	"github.com/matapao/webapps-shell/internal/resources"
)

// Only the app's own page may allocate a channel. Neither an owner field
// nor a caller-chosen identifier can select another installation.
func (s *shell) resourceRoutes(mux *http.ServeMux) {
	const path = "/shell/apps/{id}/resources"
	handler := s.guard(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if callerOf(r) != id {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		var spec resources.Spec
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
			if err != nil || jsonutil.DecodeCommand(raw, &spec) != nil {
				writeJSON(w, 400, map[string]string{"error": "invalid resource definition"})
				return
			}
		}
		lockedReply(w, revMu.RLocker(), func() (int, any) {
			app, ok := s.verifiedApp(id)
			if !ok || !s.deviceCurrent(r, id) {
				return 404, errNotFound
			}
			scope := s.resourceScope(id)
			switch r.Method {
			case http.MethodPost:
				info, err := s.resources.Allocate(scope, spec, func(key resources.Identity) (resources.Handle, error) {
					return s.openResource(app, key, spec)
				})
				switch {
				case err == nil:
					return http.StatusCreated, info
				case errors.Is(err, resources.ErrExists):
					return 409, err
				case errors.Is(err, resources.ErrFull):
					return 429, err
				default:
					return 400, err
				}
			case http.MethodDelete:
				if !s.resources.Release(scope.Identity(r.PathValue("instance"))) {
					return 404, errNotFound
				}
				return 204, nil
			default:
				return 200, map[string]any{"resources": s.resources.List(scope)}
			}
		})
	})
	mux.HandleFunc("GET "+path, handler)
	mux.HandleFunc("POST "+path, handler)
	mux.HandleFunc("DELETE "+path+"/{instance}", handler)
}

func (s *shell) resourceScope(app string) resources.Scope {
	return resources.Scope{App: app, Installation: metaOf(s.data, app).Installation}
}

type connectorInstance struct {
	g      *graph.Graph
	client string
	id     resources.Identity
}

func (c *connectorInstance) Active() bool { return c.g.HasInstance(c.client, c.id) }
func (c *connectorInstance) Close()       { c.g.Release(c.client, c.id) }

func (s *shell) openResource(app AppInfo, id resources.Identity, spec resources.Spec) (resources.Handle, error) {
	switch spec.Kind {
	case "connector":
		n := s.turns.resolveTool(spec.Target, app.ID)
		if n == nil || spec.Method != "" {
			return nil, resources.ErrUnavailable
		}
		if _, ok := s.turns.toolGrant(n, app.ID); !ok {
			return nil, resources.ErrUnavailable
		}
		_, client := s.g.Owner(n)
		origin := &graph.Origin{App: id.App, Installation: id.Installation, Instance: id.Instance}
		if err := s.g.Allocate(n, origin); err != nil {
			return nil, err
		}
		return &connectorInstance{g: s.g, client: client, id: id}, nil
	case "https":
		grant, status := httpsGrant(app, spec.Target, spec.Method)
		if status != 0 {
			return nil, resources.ErrUnavailable
		}
		return newPageChannel(grant)
	default:
		return nil, errors.New("resource kind must be connector or https")
	}
}
