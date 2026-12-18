// Package rooms is live messaging between an app's pages: rooms with members
// in roles the app names, a leader, messages to everyone, the leader or one
// member, each member's short state, and joining by invite, ticket, code or a
// link (a QR). Every message is a CloudEvent; nothing is kept past the room.
// It knows no app: the app says what its roles, messages and states mean.
package rooms

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/coder/websocket"

	"github.com/matapao/indre/group"
	"github.com/matapao/indre/port"
	"github.com/matapao/webapps-shell/internal/jsonutil"
)

// Close codes: RFC 6455's, and the rooms' own.
const (
	CloseNormal    = websocket.StatusNormalClosure
	CloseData      = websocket.StatusInvalidFramePayloadData
	ClosePolicy    = websocket.StatusPolicyViolation
	CloseTooBig    = websocket.StatusMessageTooBig
	CloseReplaced  = websocket.StatusCode(4001) // the same member connected again
	CloseRoomEnded = websocket.StatusCode(4002)
)

// Protocol is the WebSocket subprotocol a page's socket asks for.
const Protocol = "webapps.rooms.v1"

// Public pages share the same manager as local apps. Bound both individual
// messages and retained data, including disconnected members and tickets.
const (
	defaultGrace = 90 * time.Second
	leaderGrace  = 2500 * time.Millisecond // a leader away this long hands on
	idleRoom     = 20 * time.Minute        // a room with nobody connected this long ends
	unjoined     = 2 * time.Minute         // and one nobody joined, this long
	ticketLife   = 5 * time.Minute
	wrongPerConn = 10  // wrong codes a socket may try
	wrongPerApp  = 120 // and all of an app's in a minute
	queued       = 512 // messages waiting for a slow reader, past which it goes
	behind       = 32  // messages waiting, past which a droppable one isn't sent
	keepAlive    = 25 * time.Second
	writeWait    = 10 * time.Second // a reader that stopped reading goes
	codeLetters  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLen      = 5

	maxFrame                     = 5 << 20
	maxText                      = 128 << 10
	maxState                     = 8 << 10
	maxMeta                      = 4 << 10
	maxTickets                   = 128 // per room
	appClients, totalClients     = 128, 384
	appMembers, totalMembers     = 512, 2048
	appRoomLimit, totalRoomLimit = 64, 256
	maxLifetime                  = 24 * time.Hour
)

// Manager holds every app's rooms, in memory alone.
type Manager struct {
	mu             sync.Mutex
	apps           map[string]*appRooms
	qr             func(text string) (string, error) // a QR code of text, as a data URL
	stop           chan struct{}
	once           sync.Once
	clients        map[*client]struct{}
	closed         bool
	rooms, members int
	flowMu         sync.Mutex // shared byte and rate counters, independent of room state
	traffic        traffic
}

type appRooms struct {
	rooms            map[string]*room
	codes            map[string]*room
	wrong            int
	wrongAt          time.Time
	clients, members int
	traffic          traffic
}

type room struct {
	id, app       string
	owner, invite string // secrets: the opener's, and anyone's it gives
	code          string
	participants  int
	observers     int
	listed, open  bool
	meta          json.RawMessage
	grace         time.Duration
	members       group.Members[*member]
	leader        int
	leaderAway    time.Time
	tickets       map[string]ticket
	created       time.Time
	empty         time.Time // since nobody is connected; zero while someone is
	closed        bool
}

type member struct {
	n        int
	name     string
	role     string
	observer bool
	resume   string
	c        *client // nil while away
	away     time.Time
	state    json.RawMessage
}

type ticket struct {
	role, name string
	observer   bool
	until      time.Time
}

// New is a manager of rooms; qr draws a link's QR code.
func New(qr func(string) (string, error)) *Manager {
	m := &Manager{clients: map[*client]struct{}{}, apps: map[string]*appRooms{}, qr: qr, stop: make(chan struct{})}
	go m.sweep()
	return m
}

// Close ends every room.
func (m *Manager) Close() {
	m.once.Do(func() {
		close(m.stop)
		m.mu.Lock()
		m.closed = true
		for _, a := range m.apps {
			for _, r := range a.rooms {
				m.endLocked(r, "stopping")
			}
		}
		m.disconnectLocked(nil)
	})
}

// Forget closes open rooms and sockets, including sockets that have not
// joined a room yet. A pending upgrade must still belong to the same group.
func (m *Manager) Forget(app string) {
	m.mu.Lock()
	a := m.apps[app]
	if a == nil {
		m.mu.Unlock()
		return
	}
	for _, r := range a.rooms {
		m.endLocked(r, "app replaced")
	}
	delete(m.apps, app)
	m.disconnectLocked(a)
}

// disconnectLocked releases the manager lock before closing sockets. A nil
// group means the whole manager is stopping.
func (m *Manager) disconnectLocked(group *appRooms) {
	var sockets []*websocket.Conn
	for c := range m.clients {
		if group != nil && c.group != group {
			continue
		}
		if c.stream != nil {
			c.end(websocket.StatusGoingAway, "")
		} else if c.ws != nil {
			sockets = append(sockets, c.ws)
		}
	}
	m.mu.Unlock()
	for _, ws := range sockets {
		_ = ws.CloseNow()
	}
}

func (m *Manager) admit(w http.ResponseWriter, app, origin string, current func() bool, stream *stream) *client {
	m.mu.Lock()
	a := m.app(app)
	if m.closed || current != nil && !current() || len(m.clients) >= totalClients || a.clients >= appClients {
		m.mu.Unlock()
		http.Error(w, "room sockets unavailable", http.StatusServiceUnavailable)
		return nil
	}
	c := &client{m: m, app: app, group: a, origin: origin, out: make(port.Queue[frame], queued), done: make(chan struct{}),
		source: "/apps/" + app + "/rooms", stream: stream}
	m.clients[c] = struct{}{}
	a.clients++
	m.mu.Unlock()
	return c
}

func (c *client) unregister() {
	c.m.mu.Lock()
	delete(c.m.clients, c)
	c.group.clients--
	c.m.mu.Unlock()
}

// ServeCurrent rechecks the installation at admission. A verified page
// supplies its origin. An empty origin allows only capability-based joins
// and member messages in the joined room.
func (m *Manager) ServeCurrent(w http.ResponseWriter, r *http.Request, app, origin string, current func() bool) {
	c := m.admit(w, app, origin, current, nil)
	if c == nil {
		return
	}
	defer c.unregister()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Protocol}})
	if err != nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.apps[app] != c.group {
		m.mu.Unlock()
		_ = ws.CloseNow()
		return
	}
	c.ws = ws
	m.mu.Unlock()
	if ws.Subprotocol() != Protocol {
		_ = ws.Close(websocket.StatusProtocolError, "subprotocol "+Protocol+" only")
		return
	}
	ws.SetReadLimit(maxFrame)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	go c.writer(ctx)
	code, reason := c.reader(ctx)
	c.left() // away at once: the close's own handshake may take a while
	c.end(code, reason)
}

func (m *Manager) app(id string) *appRooms {
	a := m.apps[id]
	if a == nil {
		a = &appRooms{rooms: map[string]*room{}, codes: map[string]*room{}}
		m.apps[id] = a
	}
	return a
}

// left: the socket closed. A member is away until its grace ends.
func (c *client) left() {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	r, me := c.room, c.me
	if r == nil || me == nil || me.c != c {
		return
	}
	me.c, me.away = nil, time.Now()
	if r.leader == me.n {
		r.leaderAway = me.away
	}
	if r.connected() == 0 {
		r.empty = me.away
	}
	c.m.membersLocked(r)
}

// ---------------------------------------------------------------- events ---

type openData struct {
	Participants int             `json:"participants"`
	Observers    *int            `json:"observers"`
	Code         bool            `json:"code"`
	Listed       bool            `json:"listed"`
	Open         bool            `json:"open"`
	Meta         json.RawMessage `json:"meta"`
	Grace        int             `json:"grace"` // seconds
}

// Only omission allows a code or the current leader's room to select the target.
type roomID string

func (id *roomID) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*string)(id)); err != nil || *id == "" {
		return errors.New("expected a room id")
	}
	return nil
}

type joinData struct {
	Room     roomID `json:"room"`
	Invite   string `json:"invite"`
	Ticket   string `json:"ticket"`
	Resume   string `json:"resume"`
	Code     string `json:"code"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Observer bool   `json:"observer"`
}

// command decodes the whole options object before using any of its fields.
// Opening a room and making a link also work without options.
func (c *client) command(e event.Event, dst any) bool {
	b := bytes.TrimSpace(e.Data())
	if len(b) == 0 && (e.Type() == TypeOpen || e.Type() == TypeLink) {
		return true
	}
	if e.DataBase64 || jsonutil.DecodeObject(b, dst) != nil {
		c.fail(e, "invalid", "room options must be a valid JSON object")
		return false
	}
	return true
}

func (c *client) handle(e event.Event) {
	m := c.m
	// Rendering a QR code does not need the manager lock.
	if e.Type() == TypeQR && c.origin != "" {
		var d struct{ Text string }
		if !c.command(e, &d) {
			return
		}
		if !strings.HasPrefix(d.Text, c.origin+"/") || len(d.Text) > 1024 || m.qr == nil {
			c.fail(e, "invalid", "a QR code of a link of this app's own")
			return
		}
		png, err := m.qr(d.Text)
		if err != nil {
			c.fail(e, "invalid", err.Error())
			return
		}
		c.sendEvent(c.answer(e, TypeQRCode, map[string]string{"text": d.Text, "qr": png}))
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.apps[c.app] != c.group {
		return
	}
	if c.origin == "" && e.Type() != TypeJoin {
		// A capability admits a member, even a leader, to this room only.
		member := e.Type() == TypeSend || e.Type() == TypeState || e.Type() == TypeLeave || e.Type() == TypeTime
		if c.me == nil || !member {
			c.fail(e, "forbidden", "a room capability permits member messages only")
			return
		}
	}
	switch e.Type() {
	case TypeOpen:
		c.openLocked(e)
	case TypeJoin:
		c.joinLocked(e)
	case TypeList:
		c.sendEvent(c.answer(e, TypeRooms, map[string]any{"rooms": m.listLocked(c.app)}))
	case TypeSend:
		c.sendLocked(e)
	case TypeState:
		if c.me == nil {
			c.fail(e, "not-joined", "join a room first")
			return
		}
		state, err := jsonData(e)
		if err != nil {
			c.fail(e, "invalid", "a state is JSON")
			return
		}
		if len(state) > maxState {
			c.fail(e, "limit", "member state too large")
			return
		}
		out := newEvent(c.roomSource(), TypeState, nil)
		if state != nil {
			_ = out.SetData(event.ApplicationJSON, state)
		}
		out.SetExtension(extFrom, c.me.n)
		if !m.fanout(c.room.clients(), eventFrame(out), false) {
			c.fail(e, "limit", "room traffic limit")
			return
		}
		c.me.state = state
	case TypeLink:
		c.linkLocked(e)
	case TypeMeta:
		c.metaLocked(e)
	case TypeClose:
		var d struct {
			Room  roomID
			Owner string
		}
		if !c.command(e, &d) {
			return
		}
		r := c.group.rooms[string(d.Room)]
		if r == nil || !same(d.Owner, r.owner) {
			c.fail(e, "forbidden", "only its opener ends a room")
			return
		}
		c.sendEvent(c.answer(e, TypeOK, nil))
		m.endLocked(r, "closed")
	case TypeLeave:
		if c.me != nil {
			r, me := c.room, c.me
			c.room, c.me = nil, nil
			m.removeLocked(r, me)
		}
		c.sendEvent(c.answer(e, TypeOK, nil))
	case TypeTime:
		c.sendEvent(c.answer(e, TypeTime, map[string]int64{"time": time.Now().UnixMilli()}))
	default:
		c.fail(e, "unknown-type", "no such type: "+e.Type())
	}
}

func (c *client) roomSource() string { return c.source + "/" + c.room.id }

func (c *client) openLocked(e event.Event) {
	var d openData
	if !c.command(e, &d) {
		return
	}
	a := c.group
	if len(d.Meta) > maxMeta || len(a.rooms) >= appRoomLimit || c.m.rooms >= totalRoomLimit {
		c.fail(e, "limit", "room or metadata limit reached")
		return
	}
	r := &room{id: newID(6), app: c.app, owner: newID(24), invite: newID(24), participants: 8, observers: 4,
		listed: d.Listed, open: d.Open, meta: d.Meta, grace: defaultGrace, members: map[int]*member{},
		tickets: map[string]ticket{}, created: time.Now(), empty: time.Now()}
	if d.Participants > 0 {
		r.participants = d.Participants
	}
	if d.Observers != nil {
		r.observers = max(0, *d.Observers)
	}
	if d.Grace > 0 {
		r.grace = time.Duration(min(d.Grace, int(maxLifetime/time.Second))) * time.Second
	}
	if d.Code {
		for {
			r.code = newCode()
			if a.codes[r.code] == nil {
				break
			}
		}
	}
	if c.sendEvent(c.answer(e, TypeOpened, map[string]string{"room": r.id, "owner": r.owner, "invite": r.invite, "code": r.code})) {
		c.m.rooms++
		a.rooms[r.id] = r
		if r.code != "" {
			a.codes[r.code] = r
		}
	}
}

// newCode is a short code a person can type: 32 letters and digits, none
// that looks like another.
func newCode() string {
	b := make([]byte, codeLen)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = codeLetters[int(b[i])%len(codeLetters)] // 256 is a multiple of 32: even
	}
	return string(b)
}

// readCode is a code as a person types it: any case, spaces and dashes left out.
func readCode(s string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
}

func same(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func clean(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// role is an app's word for a member's part: a-z, 0-9 and dashes.
func role(s string) (string, bool) {
	if len(s) > 24 {
		return "", false
	}
	for _, ch := range s {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' {
			return "", false
		}
	}
	return s, true
}

func (c *client) joinLocked(e event.Event) {
	var d joinData
	if !c.command(e, &d) {
		return
	}
	if c.me != nil {
		c.fail(e, "joined", "a socket is in one room; open another for another")
		return
	}
	a := c.group
	var r *room
	if d.Code != "" {
		r = c.roomByCodeLocked(e, d.Code)
		if r == nil {
			return
		}
		if d.Room != "" && string(d.Room) != r.id {
			c.fail(e, "invalid", "room and code do not match")
			return
		}
	} else {
		r = a.rooms[string(d.Room)]
	}
	if r == nil || r.closed {
		c.fail(e, "gone", "no such room")
		return
	}
	// Coming back: the same member, its place kept.
	if d.Resume != "" {
		for _, me := range r.members {
			if same(d.Resume, me.resume) {
				c.welcomeLocked(e, r, me)
				return
			}
		}
		c.fail(e, "expired", "that place is gone")
		return
	}
	rl, ok := role(d.Role)
	if !ok {
		c.fail(e, "invalid", "a role is up to 24 of a-z, 0-9 and dashes")
		return
	}
	if a.members >= appMembers || c.m.members >= totalMembers {
		c.fail(e, "limit", "room membership limit reached")
		return
	}
	name, observer := clean(d.Name, 24), d.Observer
	switch {
	case d.Ticket != "":
		t, ok := r.tickets[d.Ticket]
		if !ok || time.Now().After(t.until) {
			c.fail(e, "expired", "that link is used or expired")
			return
		}
		if t.role != "" {
			rl = t.role
		}
		if t.name != "" {
			name = t.name
		}
		observer = observer || t.observer
	case d.Code != "", same(d.Invite, r.invite):
	case c.origin != "" && (same(d.Owner, r.owner) || r.open):
	default:
		c.fail(e, "forbidden", "an invite, ticket or code is needed")
		return
	}
	players, watchers := r.counts()
	if !observer && players >= r.participants {
		observer = true
	}
	if observer && watchers >= r.observers {
		c.fail(e, "full", "the room is full")
		return
	}
	n := 1
	for ; n <= 253 && r.members[n] != nil; n++ {
	}
	if n > 253 {
		c.fail(e, "full", "the room is full")
		return
	}
	me := &member{n: n, name: name, role: rl, observer: observer, resume: newID(24)}
	r.members[n] = me
	if !c.welcomeLocked(e, r, me) {
		delete(r.members, n)
		return
	}
	delete(r.tickets, d.Ticket)
	a.members++
	c.m.members++
}

// Check before looking up the code, even on a fresh socket. Other ways
// of joining, including resuming a member, need no code.
func (c *client) roomByCodeLocked(e event.Event, code string) *room {
	a := c.group
	now := time.Now()
	if c.wrong >= wrongPerConn || a.wrong >= wrongPerApp && now.Sub(a.wrongAt) < time.Minute {
		c.fail(e, "rate", "too many wrong codes: wait a minute")
		c.closeAfter(ClosePolicy, "too many wrong codes")
		return nil
	}
	if r := a.codes[readCode(code)]; r != nil {
		return r
	}
	if now.Sub(a.wrongAt) >= time.Minute {
		a.wrong, a.wrongAt = 0, now
	}
	c.wrong++
	a.wrong++
	c.fail(e, "forbidden", "no room has that code")
	return nil
}

func (r *room) counts() (players, watchers int) {
	for _, me := range r.members {
		if me.observer {
			watchers++
		} else {
			players++
		}
	}
	return players, watchers
}

func (r *room) connected() int {
	n := 0
	for _, me := range r.members {
		if me.c != nil {
			n++
		}
	}
	return n
}

type memberView struct {
	N         int             `json:"n"`
	Name      string          `json:"name"`
	Role      string          `json:"role,omitempty"`
	Observer  bool            `json:"observer,omitempty"`
	Connected bool            `json:"connected"`
	State     json.RawMessage `json:"state,omitempty"`
}

func (r *room) view() []memberView {
	out := make([]memberView, 0, len(r.members))
	for _, me := range r.members {
		out = append(out, memberView{N: me.n, Name: me.name, Role: me.role, Observer: me.observer, Connected: me.c != nil, State: me.state})
	}
	slices.SortFunc(out, func(a, b memberView) int { return a.N - b.N })
	return out
}

// Commit a join or resume only once its welcome fits. On a full queue,
// leave the ticket or previous connection available for another attempt.
func (c *client) welcomeLocked(e event.Event, r *room, me *member) bool {
	old, leader := me.c, r.leader
	me.c = c
	if r.leader == 0 && !me.observer {
		r.leader = me.n
	}
	if !c.sendEvent(c.answer(e, TypeWelcome, map[string]any{
		"room": r.id, "code": r.code, "meta": r.meta, "leader": r.leader, "resume": me.resume,
		"you":     memberView{N: me.n, Name: me.name, Role: me.role, Observer: me.observer, Connected: true, State: me.state},
		"members": r.view(),
	})) {
		me.c, r.leader = old, leader
		return false
	}
	if old != nil {
		old.room, old.me = nil, nil
		old.closeAfter(CloseReplaced, "connected again")
	}
	c.room, c.me = r, me
	r.empty, me.away = time.Time{}, time.Time{}
	if r.leader == me.n {
		r.leaderAway = time.Time{}
	}
	c.m.membersLocked(r)
	return true
}

// membersLocked tells everyone connected who is in the room now.
func (m *Manager) membersLocked(r *room) {
	m.notifyLocked(r.clients(), r.snapshot())
}

func (r *room) snapshot() event.Event {
	return newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeMembers, map[string]any{"members": r.view(), "leader": r.leader})
}

// Membership snapshots can be large. Retry only the clients whose copies
// did not fit the shared budget, coalescing changes into the next snapshot.
func (m *Manager) notifyLocked(targets []*client, e event.Event) {
	f := eventFrame(e)
	for _, c := range targets {
		if !m.fanout([]*client{c}, f, false) {
			c.refresh = true
		} else if e.Type() == TypeMembers {
			c.refresh = false
		}
	}
}

func (r *room) clients() []*client {
	all, _ := r.targets("all", 0) // server events have no sending member
	return all
}

// Collect the recipients before charging shared capacity for the broadcast.
func (r *room) targets(to string, from int) ([]*client, error) {
	var clients []*client
	err := r.members.Send(to, from, r.leader, func(me *member) {
		if me.c != nil {
			clients = append(clients, me.c)
		}
	})
	return clients, err
}

func (c *client) sendLocked(e event.Event) {
	if c.me == nil {
		c.fail(e, "not-joined", "join a room first")
		return
	}
	to, err := c.room.targets(toOf(e), c.me.n)
	if err != nil {
		c.fail(e, "invalid", err.Error())
		return
	}
	out := group.Message(e, c.roomSource(), TypeMessage, c.me.n)
	if !c.m.fanout(to, eventFrame(out), false) {
		c.fail(e, "limit", "room traffic limit")
	}
}

// binary is a binary message: its channel, whom it is for (0 everyone, 255
// the leader, else a member's number), its flags (1: droppable, as a
// stream's frames are, for a reader already behind) and its bytes, which pass
// as they are.
func (c *client) binary(msg []byte) error {
	if len(msg) < 3 {
		return errors.New("a binary message starts with its channel, whom it is for and its flags")
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if c.me == nil {
		return errors.New("join a room first")
	}
	to := "all"
	switch msg[1] {
	case 0:
	case 255:
		to = "leader"
	default:
		to = strconv.Itoa(int(msg[1]))
	}
	targets, err := c.room.targets(to, c.me.n)
	if err != nil {
		return err
	}
	out := msg            // Read gives this frame its own storage
	out[1] = byte(c.me.n) //nolint:gosec // G115: a member's number is 1 to 253
	droppable := msg[2]&1 != 0
	if !c.m.fanout(targets, frame{typ: websocket.MessageBinary, b: out}, droppable) && !droppable {
		return errors.New("room traffic limit")
	}
	return nil
}

type linkData struct {
	Room     roomID `json:"room"`
	Owner    string `json:"owner"`
	Role     string `json:"role"`
	Name     string `json:"name"`
	Observer bool   `json:"observer"`
	TTL      int    `json:"ttl"` // seconds
}

// managedRoom returns a room the caller owns or currently leads.
func (c *client) managedRoom(id, owner string) *room {
	if owner != "" {
		if r := c.group.rooms[id]; r != nil && same(owner, r.owner) {
			return r
		}
	} else if c.me != nil && c.room.leader == c.me.n && (id == "" || id == c.room.id) {
		return c.room
	}
	return nil
}

func (c *client) linkLocked(e event.Event) {
	var d linkData
	if !c.command(e, &d) {
		return
	}
	r := c.managedRoom(string(d.Room), d.Owner)
	if r == nil {
		c.fail(e, "forbidden", "the room's opener or leader makes its links")
		return
	}
	rl, ok := role(d.Role)
	if !ok {
		c.fail(e, "invalid", "a role is up to 24 of a-z, 0-9 and dashes")
		return
	}
	if len(r.tickets) >= maxTickets {
		c.fail(e, "limit", "ticket limit reached")
		return
	}
	life := ticketLife
	if d.TTL > 0 {
		life = time.Duration(min(d.TTL, int(maxLifetime/time.Second))) * time.Second
	}
	t := newID(18)
	until := time.Now().Add(life)
	if c.sendEvent(c.answer(e, TypeLinked, map[string]any{"room": r.id, "ticket": t, "until": until.UTC().Format(time.RFC3339)})) {
		r.tickets[t] = ticket{role: rl, name: clean(d.Name, 24), observer: d.Observer, until: until}
	}
}

func (c *client) metaLocked(e event.Event) {
	var d struct {
		Room  roomID          `json:"room"`
		Owner string          `json:"owner"`
		Meta  json.RawMessage `json:"meta"`
	}
	if !c.command(e, &d) {
		return
	}
	if d.Meta == nil {
		c.fail(e, "invalid", "meta is required")
		return
	}
	r := c.managedRoom(string(d.Room), d.Owner)
	if r == nil {
		c.fail(e, "forbidden", "the room's opener or leader sets its meta")
		return
	}
	if len(d.Meta) > maxMeta {
		c.fail(e, "limit", "room metadata too large")
		return
	}
	r.meta = d.Meta
	c.sendEvent(c.answer(e, TypeOK, nil))
}

type listed struct {
	Room         string          `json:"room"`
	Meta         json.RawMessage `json:"meta,omitempty"`
	Players      int             `json:"players"`
	Watchers     int             `json:"watchers"`
	Participants int             `json:"participants"`
	Observers    int             `json:"observers"`
	Open         bool            `json:"open,omitempty"`
	Created      time.Time       `json:"created"`
}

func (m *Manager) listLocked(app string) []listed {
	out := []listed{}
	for _, r := range m.app(app).rooms {
		if !r.listed || r.closed {
			continue
		}
		p, w := r.counts()
		out = append(out, listed{Room: r.id, Meta: r.meta, Players: p, Watchers: w, Participants: r.participants,
			Observers: r.observers, Open: r.open, Created: r.created.UTC()})
	}
	slices.SortFunc(out, func(a, b listed) int {
		if order := b.Created.Compare(a.Created); order != 0 {
			return order
		}
		return strings.Compare(a.Room, b.Room)
	})
	return out
}

// removeLocked takes me out of r, and the lead with it.
func (m *Manager) removeLocked(r *room, me *member) {
	delete(r.members, me.n)
	m.members--
	m.app(r.app).members--
	if r.leader == me.n {
		r.leader, r.leaderAway = 0, time.Time{}
		m.electLocked(r)
	}
	if r.connected() == 0 && r.empty.IsZero() {
		r.empty = time.Now()
	}
	m.membersLocked(r)
}

// electLocked hands the lead to the lowest-numbered connected participant.
// With everyone away, the next participant to come online takes the lead.
func (m *Manager) electLocked(r *room) {
	best := 0
	for n, me := range r.members {
		if me.observer {
			continue
		}
		if me.c != nil && (best == 0 || n < best) {
			best = n
		}
	}
	if best != r.leader {
		r.leader, r.leaderAway = best, time.Time{}
		m.notifyLocked(r.clients(), newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeLeader, map[string]int{"leader": best}))
	}
}

// endLocked ends r: every member hears why, and their sockets close.
func (m *Manager) endLocked(r *room, reason string) {
	if r.closed {
		return
	}
	r.closed = true
	m.notifyLocked(r.clients(), newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeClosed, map[string]string{"reason": reason}))
	for _, me := range r.members {
		if c := me.c; c != nil {
			c.room, c.me = nil, nil
			c.closeAfter(CloseRoomEnded, reason)
		}
	}
	a := m.app(r.app)
	m.rooms--
	m.members -= len(r.members)
	a.members -= len(r.members)
	delete(a.rooms, r.id)
	if r.code != "" && a.codes[r.code] == r {
		delete(a.codes, r.code)
	}
}

// sweep hands on leads, lets members past their grace go, and ends idle and
// old rooms.
func (m *Manager) sweep() {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		m.mu.Lock()
		now := time.Now()
		for id, a := range m.apps {
			if a.clients == 0 && len(a.rooms) == 0 && now.Sub(a.wrongAt) > time.Minute && now.Sub(a.traffic.since) > time.Second {
				delete(m.apps, id)
				continue
			}
			for _, r := range a.rooms {
				changed := false
				var pending []*client
				for _, me := range r.members {
					if me.c != nil && me.c.refresh {
						pending = append(pending, me.c)
					}
					if me.c == nil && now.Sub(me.away) > r.grace {
						delete(r.members, me.n)
						m.members--
						m.app(r.app).members--
						changed = true
					}
				}
				for t, tk := range r.tickets {
					if now.After(tk.until) {
						delete(r.tickets, t)
					}
				}
				if me := r.members[r.leader]; me == nil || (me.c == nil && !r.leaderAway.IsZero() && now.Sub(r.leaderAway) > leaderGrace) {
					m.electLocked(r)
				}
				if changed {
					m.membersLocked(r)
				} else if len(pending) != 0 {
					m.notifyLocked(pending, r.snapshot())
				}
				switch {
				case len(r.members) == 0 && now.Sub(r.empty) > unjoined, !r.empty.IsZero() && now.Sub(r.empty) > idleRoom:
					m.endLocked(r, "idle")
				}
			}
		}
		m.mu.Unlock()
	}
}
