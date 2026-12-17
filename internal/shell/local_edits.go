package shell

import (
	"errors"
	"path/filepath"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// turnEdits lives only on the owner's per-turn MCP server. Its handlers may
// run concurrently. Once the server drains, the turn owns the results.
type turnEdits struct {
	turn       *turn
	mu         sync.Mutex
	seen       map[string]string
	savedApp   string
	savedBuild string
	pending    func() (AppInfo, string, error)
	review     func(*networkChange) bool
	cancelled  <-chan struct{}
}

// A folder is only an import. Existing apps use the version and permission
// checks in deploy, even if the folder happens to have the same app id.
func (e *turnEdits) install(s *shell, folder string) (AppInfo, error) {
	if !filepath.IsAbs(folder) {
		return AppInfo{}, errors.New("the folder must be an absolute path")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	app, err := s.applyInstall(folder, folder, installation{kind: "folder", newOnly: true, fromChat: true})
	if err == nil {
		revMu.RLock()
		e.savedApp, e.savedBuild = app.ID, s.appAccess(app.ID).build
		revMu.RUnlock()
	}
	return app, err
}

func (e *turnEdits) currentSave(s *shell) bool {
	if e.savedApp == "" {
		return false
	}
	revMu.RLock()
	defer revMu.RUnlock()
	_, ok := s.installed(e.savedApp)
	return ok && s.appAccess(e.savedApp).build == e.savedBuild
}

func (e *turnEdits) tools(s *shell) []appTool {
	deploy := deployAppDefinition(e.review != nil)
	if id := e.turn.spec.Make; id != "" {
		deploy.Description += " Send all changes for the open app (" + id + ") in one call. They apply when this turn succeeds."
	} else {
		deploy.Description += " Include index.html when creating an app. Before editing, use read_app in this turn."
	}
	return []appTool{
		{tool: readAppDefinition(), run: func(args map[string]any) *mcp.CallToolResult {
			id := str(args, "app")
			if target := e.turn.spec.Make; target != "" && id != target {
				return errorResult("Only the app open in this editor is available.")
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			revMu.RLock()
			defer revMu.RUnlock()
			result := s.readAppTool(args)
			if !result.IsError && e.pending == nil {
				now := s.installedFingerprint(id)
				if previous := e.seen[id]; previous != "" && previous != now {
					delete(e.seen, id)
					return errorResult("The app changed during this turn. Read it again before editing.")
				}
				e.seen[id] = now
			}
			return result
		}},
		{tool: deploy, run: func(args map[string]any) *mcp.CallToolResult {
			e.mu.Lock()
			defer e.mu.Unlock()
			return s.deployTool(appEditor{local: e}, e.turn.spec.ownerLabel(), args)
		}},
	}
}

// Replacing the maker's current working directory while the CLI is still
// running would strand it in the previous version. Finish after it exits.
func (e *turnEdits) queue(s *shell, id string, made bool, save func() (AppInfo, string, error)) *mcp.CallToolResult {
	if made || id != e.turn.spec.Make {
		return errorResult("Edit only the open app using its app id.")
	}
	if e.pending != nil {
		return errorResult("The editor already has a change to save.")
	}
	revMu.RLock()
	defer revMu.RUnlock()
	fingerprint := s.installedFingerprint(id)
	if fingerprint == "" || fingerprint == "unavailable" || (e.seen[id] != "" && e.seen[id] != fingerprint) {
		return errorResult("The app is unavailable or has changed. Read it again.")
	}
	e.seen[id] = fingerprint
	e.pending = save
	return textResult("Changes queued for WebApps. They will be saved when this turn finishes successfully.")
}

// Called with the turn and revision locks held, immediately before staging.
func (e *turnEdits) check(s *shell, id string, made bool) error {
	select {
	case <-e.cancelled:
		return errors.New("the editor has stopped")
	default:
	}
	if target := e.turn.spec.Make; target != "" && (made || id != target) {
		return errors.New("edit only the app open in the editor")
	}
	if seen := e.seen[id]; !made && (seen == "" || seen == "unavailable" || seen != s.installedFingerprint(id)) {
		delete(e.seen, id)
		return errors.New("use read_app to read the current version before editing")
	}
	return nil
}
