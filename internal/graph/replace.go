package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
		root := "skill://" + sk.Name + "/"
		if _, err := url.Parse(root + "SKILL.md"); err != nil {
			return errors.New("invalid skill name")
		}
		for path := range sk.Files {
			if _, err := url.Parse(root + path); err != nil {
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
	if err == nil {
		g.publish(next)
	}
	changed := g.changed
	g.mu.Unlock()
	if err == nil && changed != nil {
		changed("tools")
	}
	return err
}

// Under g.mu, copy only the indexes. The definitions they refer to are immutable.
func (g *Graph) copyIndexes() *Graph {
	next := &Graph{clients: maps.Clone(g.clients), nodes: maps.Clone(g.nodes), keys: maps.Clone(g.keys), revealed: maps.Clone(g.revealed), edges: maps.Clone(g.edges)}
	for k, v := range next.edges {
		next.edges[k] = maps.Clone(v)
	}
	return next
}

func (g *Graph) publish(next *Graph) {
	g.clients, g.nodes, g.keys, g.edges, g.revealed = next.clients, next.nodes, next.keys, next.edges, next.revealed
	g.stale.Store(true)
}

func (g *Graph) dropNode(name string) {
	n := g.nodes[name]
	delete(g.nodes, name)
	delete(g.keys, n.key)
	delete(g.revealed, name)
	delete(g.edges, name)
	for _, tos := range g.edges {
		delete(tos, name)
	}
}

func (g *Graph) replacement(group string, clients map[string]*Client, nodes map[string]*Node) (*Graph, error) {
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
		cp.Headers = maps.Clone(c.Headers)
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
		raw, err := json.Marshal(n)
		if err != nil {
			return nil, err
		}
		var cp Node
		if err := json.Unmarshal(raw, &cp); err != nil {
			return nil, err
		}
		if _, err := next.add(name, &cp, group); err != nil {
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
	case "app_api", "install_app", "list_apps", "add_connector", "list_connectors", "read_app", "deploy_app", "app_history", "app_changes", "restore_version":
		return true
	}
	return strings.HasPrefix(name, "graph_")
}
