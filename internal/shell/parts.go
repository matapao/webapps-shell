package shell

// The parts of WebApps the person can do without: Creator, and the agents
// that may work here. A new WebApps starts with none: the person adds apps and
// uses them, and turns on the rest in Settings. No agent starts before that,
// and only Settings looks for one.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
)

// partsFile keeps the person's choice, in the data folder.
const partsFile = "parts.json"

// agentNames are the runtimes the shell can run turns on.
var agentNames = []string{"claude-code", "codex"}

type parts struct {
	Creator bool     `json:"creator"`
	Agents  []string `json:"agents"`
}

// startParts gives a profile that was never opened none of the parts. One
// from before there was a choice has no file, and keeps them all.
func startParts(data string) error {
	for _, name := range []string{partsFile, "token", "log.jsonl"} {
		if exists(filepath.Join(data, name)) {
			return nil
		}
	}
	return writeParts(data, parts{Agents: []string{}})
}

// readParts is what the person chose. A choice that can't be read turns no
// agent on, as it may have turned one off.
func readParts(data string) parts {
	b, err := os.ReadFile(filepath.Join(data, partsFile)) //nolint:gosec // fixed name inside the selected profile
	if errors.Is(err, fs.ErrNotExist) {
		return parts{Creator: true, Agents: slices.Clone(agentNames)}
	}
	var kept parts
	if err != nil || json.Unmarshal(b, &kept) != nil {
		return parts{Agents: []string{}}
	}
	p := parts{Creator: kept.Creator, Agents: []string{}}
	for _, name := range agentNames {
		if slices.Contains(kept.Agents, name) {
			p.Agents = append(p.Agents, name)
		}
	}
	return p
}

func writeParts(data string, p parts) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(data, partsFile), append(b, '\n'))
}

func (s *shell) agentOn(name string) bool {
	return slices.Contains(readParts(s.data).Agents, name)
}

// agentsOn is the agents that may work here, as they are now. With none on,
// none is looked for.
func (s *shell) agentsOn(ctx context.Context) []runtimeStatus {
	on := readParts(s.data).Agents
	out := []runtimeStatus{}
	if len(on) == 0 {
		return out
	}
	for _, rt := range s.Runtimes(ctx) {
		if slices.Contains(on, rt.Runtime) {
			out = append(out, rt)
		}
	}
	return out
}

// partRoutes: PUT /shell/parts {creator?, agents?: {name: on}} changes what it
// names and answers all of it. GET /shell/apps tells the person's page.
func (s *shell) partRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /shell/parts", s.personal(func(w http.ResponseWriter, r *http.Request) {
		var change struct {
			Creator *bool           `json:"creator"`
			Agents  map[string]bool `json:"agents"`
		}
		if !readObject(w, r, 1<<10, &change) {
			return
		}
		// A turn starts under the same lock, so none starts on an agent as it is turned off.
		lockedReply(w, &s.turns.mu, func() (int, any) {
			p := readParts(s.data)
			if change.Creator != nil {
				p.Creator = *change.Creator
			}
			for name, on := range change.Agents {
				if !slices.Contains(agentNames, name) {
					return 400, map[string]any{"error": "no such agent"}
				}
				if !on && s.turns.worksLocked(name) {
					return 409, map[string]any{"error": fmt.Sprintf("%s is working. Let it finish or stop it first", runtimeName(name))}
				}
				p.Agents = slices.DeleteFunc(p.Agents, func(a string) bool { return a == name })
				if on {
					p.Agents = append(p.Agents, name)
				}
			}
			slices.SortFunc(p.Agents, cmp.Compare[string])
			if err := writeParts(s.data, p); err != nil {
				return 500, map[string]any{"error": err.Error()}
			}
			return 200, p
		})
	}))
}
