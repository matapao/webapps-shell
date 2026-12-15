// Package resources owns the identity and lifetime of the instances an
// installed app allocates. A display name never grants access.
package resources

import (
	"cmp"
	"crypto/rand"
	"errors"
	"regexp"
	"slices"
	"sync"
)

// Identity is derived from the authenticated application, its installation
// and a shell-issued instance ID. An empty Instance denotes the default.
type Identity struct {
	App, Installation, Instance string
}

// Scope is chosen by the shell, never by the resource definition.
type Scope struct {
	App, Installation string
}

func (s Scope) Identity(instance string) Identity {
	return Identity{App: s.App, Installation: s.Installation, Instance: instance}
}

// Spec names an existing permission. Only the resource adapter decides how
// to resolve Target. It must never trust a caller-supplied service address.
type Spec struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Target string `json:"target"`
	Method string `json:"method,omitempty"`
}

// Info is the entire public representation. An ID cannot be reused after
// deletion, even if its replacement has the same name and target.
type Info struct {
	ID string `json:"id"`
	Spec
}

// Handle owns a live allocation. Both operations must be local and
// nonblocking. A released handle must reject existing references too.
type Handle interface {
	Active() bool
	Close()
}

type entry struct {
	info   Info
	handle Handle
}

type transient struct {
	app    string
	handle Handle
}

// Registry is local to one running shell. Its zero value is ready to use.
type Registry struct {
	mu       sync.Mutex
	closed   bool
	entries  map[Scope]map[string]entry
	inflight map[*transient]struct{}
	uses     map[Scope]int
}

const MaxPerApp = 64

var (
	ErrExists      = errors.New("that resource name is already in use")
	ErrFull        = errors.New("release an instance before allocating another")
	ErrUnavailable = errors.New("resource unavailable")
	validName      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
)

// Allocate reserves both the name and the budget before preparing the
// handle outside the lock. Only a live, still reserved handle is published.
func (r *Registry) Allocate(s Scope, spec Spec, open func(Identity) (Handle, error)) (Info, error) {
	if s.App == "" || !validName.MatchString(spec.Name) || spec.Kind == "" || spec.Target == "" {
		return Info{}, errors.New("a resource needs a kind, target and a short name")
	}
	info := Info{ID: rand.Text(), Spec: spec}
	if err := r.reserve(s, info); err != nil {
		return Info{}, err
	}
	h, err := open(s.Identity(info.ID))
	r.mu.Lock()
	defer r.mu.Unlock()
	items := r.entries[s]
	if err != nil {
		delete(items, info.ID)
		return Info{}, err
	}
	if _, reserved := items[info.ID]; !reserved || h == nil || !h.Active() {
		delete(items, info.ID)
		if h != nil {
			h.Close()
		}
		return Info{}, ErrUnavailable
	}
	items[info.ID] = entry{info: info, handle: h}
	return info, nil
}

func (r *Registry) reserve(s Scope, info Info) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrUnavailable
	}
	items := r.live(s)
	for _, item := range items {
		if item.info.Name == info.Name && item.info.Kind == info.Kind {
			return ErrExists
		}
	}
	if len(items) >= MaxPerApp {
		return ErrFull
	}
	if items == nil {
		if r.entries == nil {
			r.entries = make(map[Scope]map[string]entry)
		}
		items = make(map[string]entry)
		r.entries[s] = items
	}
	items[info.ID] = entry{info: info} // a nil handle is an unpublished reservation
	return nil
}

// live prunes handles retired by the adapter. The caller holds mu.
func (r *Registry) live(s Scope) map[string]entry {
	items := r.entries[s]
	for id, item := range items {
		if item.handle != nil && !item.handle.Active() {
			item.handle.Close()
			delete(items, id)
		}
	}
	return items
}

// Lookup checks both the installation and the instance. The adapter must
// check its exact target again before use.
func (r *Registry) Lookup(id Identity) Handle {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.entries[Scope{id.App, id.Installation}][id.Instance]
	if !ok || item.handle == nil || !item.handle.Active() {
		return nil
	}
	return item.handle
}

func (r *Registry) List(s Scope) []Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := r.live(s)
	out := make([]Info, 0, len(items))
	for _, item := range items {
		if item.handle != nil {
			out = append(out, item.info)
		}
	}
	slices.SortFunc(out, func(a, b Info) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })
	return out
}

func (r *Registry) Release(id Identity) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := r.entries[Scope{id.App, id.Installation}]
	item, ok := items[id.Instance]
	if !ok || item.handle == nil {
		return false
	}
	delete(items, id.Instance)
	live := item.handle.Active()
	item.handle.Close()
	return live
}

// BeginUse reserves a request slot independently of named instance capacity.
// A nil result means the request was refused. Otherwise defer the result once.
func (r *Registry) BeginUse(s Scope) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || s.App == "" || r.uses[s] >= MaxPerApp {
		return nil
	}
	if r.uses == nil {
		r.uses = make(map[Scope]int)
	}
	r.uses[s]++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.uses[s]--
		if r.uses[s] == 0 {
			delete(r.uses, s)
		}
	}
}

// Track makes a single use subject to the same retirement as a named
// instance. It has no public ID and cannot be looked up or reused.
// The caller must run the returned cleanup when the operation ends.
func (r *Registry) Track(s Scope, h Handle) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || s.App == "" {
		h.Close()
		return func() {}
	}
	if r.inflight == nil {
		r.inflight = make(map[*transient]struct{})
	}
	use := &transient{app: s.App, handle: h}
	r.inflight[use] = struct{}{}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.inflight[use]; ok {
			delete(r.inflight, use)
			h.Close()
		}
	}
}

// Retire removes matching instances of an app on publication or replacement.
func (r *Registry) Retire(app string, remove func(Handle) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retire(app, remove)
}

func (r *Registry) retire(app string, remove func(Handle) bool) {
	for use := range r.inflight {
		if (r.closed || use.app == app) && (remove == nil || remove(use.handle)) {
			delete(r.inflight, use)
			use.handle.Close()
		}
	}
	for scope, items := range r.entries {
		if !r.closed && scope.App != app {
			continue
		}
		for k, item := range items {
			if item.handle == nil || remove == nil || remove(item.handle) {
				delete(items, k)
				if item.handle != nil {
					item.handle.Close()
				}
			}
		}
		if len(items) == 0 {
			delete(r.entries, scope)
		}
	}
}

func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.retire("", nil)
	r.inflight = nil
	r.entries = nil
}
