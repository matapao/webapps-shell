package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hash the session and its full audience. An app may resume only sessions
// the runtime reported to that app, even after WebApps restarts.
func (ts *turns) sessionFile(spec turnSpec, id string) string {
	keys := []string{spec.Runtime, spec.App, spec.Folder, spec.Make, id}
	app := spec.App
	if spec.Make != "" {
		app = spec.Make
	}
	if gen := metaOf(ts.s.data, app).Installation; gen != "" {
		keys = append(keys, gen)
	}
	b, _ := json.Marshal(keys)
	h := sha256.Sum256(b)
	return filepath.Join(ts.s.data, "sessions", hex.EncodeToString(h[:]))
}
func (ts *turns) ownsSession(spec turnSpec) bool {
	return fileExists(ts.sessionFile(spec, spec.Session))
}
func (ts *turns) rememberSession(spec turnSpec, id string) bool {
	if id == "" {
		return false
	}
	file := ts.sessionFile(spec, id)
	return os.MkdirAll(filepath.Dir(file), 0700) == nil && writeAtomic(file, []byte("1")) == nil
}

func validateTurnTools(spec turnSpec) error {
	for _, u := range toolUses(spec.Tools) {
		if graph.Canon(u.node) == "graph_result" {
			return errors.New("graph_result is reserved for the turn")
		}
	}
	validate := func(name string, schema map[string]any) error {
		if name == "graph_result" {
			return errors.New("graph_result is reserved for the turn")
		}
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		return gates.ValidateTool(&mcp.Tool{Name: name, InputSchema: schema})
	}
	for _, f := range spec.Functions {
		if err := validate(f.Name, f.Input); err != nil {
			return err
		}
	}
	if spec.Graph != nil {
		for _, n := range spec.Graph.Nodes {
			if n.Run != nil {
				if err := validate(n.ID, n.Input); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
