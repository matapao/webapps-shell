package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hash the session and its full audience. An app may resume only sessions
// the runtime reported to that app, even after WebApps restarts.
func (ts *turns) sessionFile(spec turnSpec, id string) string {
	b, _ := json.Marshal([]string{spec.Runtime, spec.App, spec.Folder, spec.Make, id})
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
	validate := func(name string, schema map[string]any) error {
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
