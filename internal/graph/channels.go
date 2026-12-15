package graph

import (
	"context"

	"github.com/matapao/webapps-shell/internal/resources"
)

// Only configuration and credentials are shared. The client itself serves
// the operator. Each app installation and instance has its own HTTP pool or
// MCP session, reused by all tools on that client until withdrawal.
type channel struct {
	id       resources.Identity
	borrowed bool
	revision string
	lifetime context.Context
	cancel   context.CancelFunc
	conn     conn
}

func (a *channel) current(c *Client) bool {
	return a != nil && a.lifetime.Err() == nil &&
		(!a.borrowed || c.SharingRevision == nil || c.SharingRevision(a.id.App) == a.revision)
}

// Allocate reserves a named instance through a tool the app may call.
// Authorization is checked independently of the shell-issued instance ID.
func (g *Graph) Allocate(n *Node, o *Origin) error {
	id := o.Identity()
	if id.App == "" || id.Instance == "" || !n.IsCall() {
		return resources.ErrUnavailable
	}
	owner, name := g.Owner(n)
	c := g.Client(name)
	borrowed := owner != id.App
	if owner == "" || c == nil || c.RunsHere() || borrowed && c.SharingRevision == nil ||
		c.CanSend != nil && !c.CanSend() || o.CanSend != nil && !o.CanSend() {
		return resources.ErrUnavailable
	}
	if g.channel(n, c, id, borrowed, true) == nil {
		return resources.ErrUnavailable
	}
	return nil
}

// HasInstance checks the channel and the current grant on this generation.
func (g *Graph) HasInstance(client string, id resources.Identity) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	c := g.clients[client]
	return !g.closed && c != nil && id.Instance != "" && c.channels[id].current(c)
}

// A default channel opens on first use. Only Allocate can open a named one.
// Checking the node and client again under the lock covers replacement while
// the caller or provider was being authorized.
func (g *Graph) channel(n *Node, c *Client, id resources.Identity, borrowed, allocate bool) *channel {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.clients[c.Name] != c || g.nodes[n.Name] != n {
		return nil
	}
	if old := c.channels[id]; old != nil {
		if allocate || old.borrowed != borrowed {
			return nil
		}
		if old.current(c) {
			return old
		}
		g.release(c, id)
	}
	if id.Instance != "" && !allocate {
		return nil
	}
	a := &channel{id: id, borrowed: borrowed}
	if borrowed && c.SharingRevision != nil {
		a.revision = c.SharingRevision(id.App)
		if a.revision == "" {
			return nil
		}
	}
	switch base := c.conn.(type) {
	case *httpConn:
		a.conn = newHTTPConn(c, base.base)
	case *mcpConn:
		a.conn = newMCPConn(c, base.url, base.command)
	default:
		if allocate {
			return nil
		}
		a.conn = base
	}
	a.lifetime, a.cancel = context.WithCancel(c.lifetime)
	c.channels[id] = a
	return a
}

// Release cancels only this named instance. Default channels last until
// their client or grant is withdrawn.
func (g *Graph) Release(client string, id resources.Identity) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c := g.clients[client]; !g.closed && c != nil && id.Instance != "" {
		g.release(c, id)
	}
}

// Revoke cancels this app's default channel and every instance of its grant.
// The registry publishes the change before calling Revoke.
func (g *Graph) Revoke(client, app string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c := g.clients[client]; !g.closed && c != nil {
		for id := range c.channels {
			if id.App == app {
				g.release(c, id)
			}
		}
	}
}

func (g *Graph) release(c *Client, id resources.Identity) {
	if a := c.channels[id]; a != nil {
		delete(c.channels, id)
		a.cancel()
		g.retiring.Go(a.conn.close)
	}
}
