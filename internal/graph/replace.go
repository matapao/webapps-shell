package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/jsonutil"
)

// ValidateTool checks the SDK's complete schema contract before publishing an
// untrusted definition. AddTool reports invalid definitions by panicking.
func ValidateTool(t *mcp.Tool) (err error) {
	if t == nil || t.Name == "" {
		return errors.New("a tool needs a name")
	}
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%s: invalid MCP tool schema or parameter headers", t.Name)
		}
	}()
	mcp.NewServer(&mcp.Implementation{Name: "validation", Version: Version}, nil).AddTool(t, nil)
	return nil
}

func validateAttachments(a *Attach, trusted bool) error {
	if a == nil {
		return nil
	}
	if !trusted && a.UI != nil && a.UI.File != "" {
		return errors.New("app views cannot name host files")
	}
	if sk := a.Skill; sk != nil {
		if _, err := url.Parse(sk.URI("SKILL.md")); err != nil || sk.Name == "" {
			return errors.New("invalid skill name")
		}
		for path := range sk.Files {
			if _, err := url.Parse(sk.URI(path)); err != nil {
				return errors.New("invalid skill file name")
			}
		}
	}
	for _, r := range a.Resources {
		if r == nil {
			return errors.New("missing resource")
		}
		if !trusted && r.File != "" {
			return errors.New("app resources cannot name host files")
		}
		if _, err := url.Parse(r.URI); err != nil {
			return errors.New("invalid resource URI")
		}
	}
	return nil
}

// The graph and the server must agree on every generated registration.
func (n *Node) ContractURI() string { return "webapps://node/" + n.Name }
func (n *Node) UIURI() string       { return "ui://webapps/" + n.Name }

func (n *Node) ResourceURI(r *AttachedResource) string {
	if r.URI != "" {
		return r.URI
	}
	return n.ContractURI() + "/" + strings.Join(Terms(r.Name), "-")
}

func (n *Node) PromptName() string {
	if n.Attach.Prompt.Name != "" {
		return n.Attach.Prompt.Name
	}
	return n.Name
}

func (sk *AttachedSkill) URI(path string) string {
	return "skill://" + sk.Name + "/" + strings.TrimLeft(path, "/")
}

func (n *Node) exports() []string {
	keys := []string{"resource " + n.ContractURI()}
	a := n.Attach
	if a == nil {
		return keys
	}
	for _, r := range a.Resources {
		keys = append(keys, "resource "+n.ResourceURI(r))
	}
	if a.UI != nil {
		keys = append(keys, "resource "+n.UIURI())
	}
	if a.Prompt != nil {
		keys = append(keys, "prompt "+n.PromptName())
	}
	if sk := a.Skill; sk != nil {
		keys = append(keys, "resource "+sk.URI("SKILL.md"))
		for path := range sk.Files {
			keys = append(keys, "resource "+sk.URI(path))
		}
	}
	return keys
}

// Snapshot enumerates one generation. Published nodes are immutable.
func (g *Graph) Snapshot() []*Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	nodes := make([]*Node, 0, len(g.nodes))
	for _, name := range g.sortedNames() {
		nodes = append(nodes, g.nodes[name])
	}
	return nodes
}

// ValidateReplacement checks an entire replacement without publishing it.
func (g *Graph) ValidateReplacement(group string, clients map[string]*Client, nodes map[string]*Node) error {
	g.mu.RLock()
	defer g.mu.RUnlock()
	_, err := g.replacement(group, clients, nodes)
	return err
}

// Replace publishes one app or connection's complete generation at once.
// Passing empty maps withdraws that generation, including discovered nodes.
func (g *Graph) Replace(group string, clients map[string]*Client, nodes map[string]*Node) error {
	g.mu.Lock()
	next, err := g.replacement(group, clients, nodes)
	var retired sync.WaitGroup
	if err == nil {
		for name, old := range g.clients {
			if old != next.clients[name] {
				g.retire(old, &retired)
			}
		}
		g.publish(next)
	}
	changed := g.changed
	g.mu.Unlock()
	retired.Wait()
	if err == nil && changed != nil {
		changed("tools")
	}
	return err
}

// Under g.mu, copy only the indexes. The definitions they refer to are immutable.
func (g *Graph) copyIndexes() *Graph {
	next := &Graph{clients: maps.Clone(g.clients), nodes: maps.Clone(g.nodes), keys: maps.Clone(g.keys), revealed: maps.Clone(g.revealed), edges: maps.Clone(g.edges)}
	next.exports = maps.Clone(g.exports)
	for k, v := range next.edges {
		next.edges[k] = maps.Clone(v)
	}
	return next
}

func (g *Graph) publish(next *Graph) {
	g.clients, g.nodes, g.keys, g.edges, g.revealed = next.clients, next.nodes, next.keys, next.edges, next.revealed
	g.exports = next.exports
	g.idx = nil
}

func (g *Graph) dropNode(name string) {
	n := g.nodes[name]
	for _, key := range n.exports() {
		delete(g.exports, key)
	}
	delete(g.nodes, name)
	delete(g.keys, n.key)
	delete(g.revealed, name)
	delete(g.edges, name)
	for _, tos := range g.edges {
		delete(tos, name)
	}
}

// Copy only the public definition. A registration assigns its own identity.
func cloneNode(n *Node) (*Node, error) {
	raw, err := json.Marshal(n)
	if err != nil {
		return nil, err
	}
	var cp Node
	if err := jsonutil.Decode(raw, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

func (g *Graph) replacement(group string, clients map[string]*Client, nodes map[string]*Node) (*Graph, error) {
	if g.closed {
		return nil, errors.New("the graph is closed")
	}
	if group == "" {
		return nil, errors.New("a replacement needs an owner")
	}
	next := g.copyIndexes()
	for name, n := range next.nodes {
		if n.importer == group || (n.Behind != nil && next.clients[n.Behind.Client] != nil && next.clients[n.Behind.Client].group == group) {
			next.dropNode(name)
		}
	}
	for name, c := range next.clients {
		if c.group == group {
			delete(next.clients, name)
		}
	}
	for name, c := range clients {
		if c == nil || name == "" {
			return nil, fmt.Errorf("missing client %q", name)
		}
		if next.clients[name] != nil {
			return nil, fmt.Errorf("client %q is another's", name)
		}
		cp := *c
		cp.Name, cp.group = name, group
		if err := next.PutClient(&cp); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		n := nodes[name]
		if n == nil {
			return nil, fmt.Errorf("missing node %q", name)
		}
		if b := n.Behind; b != nil && b.Client != "" && clients[b.Client] == nil {
			return nil, fmt.Errorf("node %s: client %s is outside its graph", name, b.Client)
		}
		cp, err := cloneNode(n)
		if err != nil {
			return nil, err
		}
		cp.LocalName = n.LocalName // assigned by the shell, never by a manifest
		if err := next.add(name, cp, group); err != nil {
			return nil, err
		}
	}
	for _, n := range next.nodes {
		if n.importer != group {
			continue
		}
		if n.Behind != nil {
			for _, o := range n.Behind.Opens {
				if child := next.lookup(o); child == nil || child.importer != group {
					return nil, fmt.Errorf("node %s opens a node outside its graph", n.Name)
				}
			}
		}
		if err := next.check(n); err != nil {
			return nil, err
		}
	}
	return next, nil
}

// App-controlled groups must not hide a built-in tool from the person.
func reservedTool(name string) bool {
	switch name {
	case "app_api", "install_app", "list_apps", "add_connector", "list_connectors", "read_app", "deploy_app", "app_history", "app_changes", "restore_version",
		"find_graph", "describe_graph", "call_graph", "run_graph", "result_graph":
		return true
	}
	return strings.HasPrefix(name, "graph_")
}
