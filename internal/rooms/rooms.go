// Package rooms is live messaging between an app's pages: rooms with members
// in roles the app names, a leader, messages to everyone, the leader or one
// member, each member's short state, and joining by invite, ticket, code or a
// link (a QR). Every message is a CloudEvent; nothing is kept past the room.
// It knows no app: the app says what its roles, messages and states mean.
package rooms

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/coder/websocket"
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
	members       map[int]*member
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
		var sockets []*websocket.Conn
		for c := range m.clients {
			if c.ws != nil {
				sockets = append(sockets, c.ws)
			}
		}
		m.mu.Unlock()
		for _, ws := range sockets {
			_ = ws.CloseNow()
		}
	})
}

// Serve takes a page of app as a socket; origin is the page's, as its
// browser has it. A page of another origin than the request's host is
// refused: the caller has made a page it lets in look like one of the host's.
func (m *Manager) Serve(w http.ResponseWriter, r *http.Request, app, origin string) {
	m.ServeCurrent(w, r, app, origin, nil)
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
	var sockets []*websocket.Conn
	for c := range m.clients {
		if c.group == a && c.ws != nil {
			sockets = append(sockets, c.ws)
		}
	}
	m.mu.Unlock()
	for _, ws := range sockets {
		_ = ws.CloseNow()
	}
}

// ServeCurrent rechecks the page's installation at the point of admission.
func (m *Manager) ServeCurrent(w http.ResponseWriter, r *http.Request, app, origin string, current func() bool) {
	m.mu.Lock()
	a := m.app(app)
	if m.closed || current != nil && !current() || len(m.clients) >= totalClients || a.clients >= appClients {
		m.mu.Unlock()
		http.Error(w, "room sockets unavailable", http.StatusServiceUnavailable)
		return
	}
	c := &client{m: m, app: app, group: a, origin: origin, out: make(chan frame, queued), done: make(chan struct{}),
		source: "/apps/" + app + "/rooms"}
	m.clients[c] = struct{}{}
	a.clients++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.clients, c)
		a.clients--
		m.mu.Unlock()
	}()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Protocol}})
	if err != nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.apps[app] != a {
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

// --------------------------------------------------------------- sockets ---

// frame is a message to send: text, binary, or the socket's close.
type frame struct {
	typ   websocket.MessageType
	b     []byte
	close websocket.StatusCode
}

type client struct {
	m        *Manager
	app      string
	origin   string
	source   string
	ws       *websocket.Conn
	out      chan frame
	done     chan struct{}
	gone     sync.Once
	group    *appRooms
	traffic  traffic
	stopping bool // guarded by flowMu

	// The manager's lock guards these.
	room  *room
	me    *member
	wrong int
}

// traffic counts both directions, including each copy in a broadcast. A
// separate limit on queued bytes prevents a slow reader retaining a burst.
type traffic struct {
	since                time.Time
	count, bytes, queued int
}

func (t *traffic) fits(now time.Time, n, queued int, limit int) bool {
	if now.Sub(t.since) >= time.Second {
		t.since, t.count, t.bytes = now, 0, 0
	}
	return t.count < 2048*limit && t.bytes+n <= 16<<20*limit && t.queued+queued <= 8<<20*limit
}

func (c *client) charge(n, queued int) bool {
	now := time.Now()
	if !c.traffic.fits(now, n, queued, 1) || !c.group.traffic.fits(now, n, queued, 4) || !c.m.traffic.fits(now, n, queued, 16) {
		return false
	}
	for _, t := range []*traffic{&c.traffic, &c.group.traffic, &c.m.traffic} {
		t.count++
		t.bytes += n
		t.queued += queued
	}
	return true
}

func (c *client) accept(n int) bool {
	c.m.flowMu.Lock()
	defer c.m.flowMu.Unlock()
	return !c.stopping && c.charge(n, 0)
}

func (c *client) release(n int) {
	c.m.flowMu.Lock()
	defer c.m.flowMu.Unlock()
	c.releaseLocked(n)
}

func (c *client) releaseLocked(n int) {
	n = min(n, c.traffic.queued) // end may already have released the whole queue
	c.traffic.queued -= n
	c.group.traffic.queued -= n
	c.m.traffic.queued -= n
}

// send queues a frame: a reader too slow to take it goes.
func (c *client) send(f frame) {
	c.m.flowMu.Lock()
	defer c.m.flowMu.Unlock()
	if c.stopping {
		return
	}
	if len(c.out) < cap(c.out) && c.charge(len(f.b), len(f.b)) {
		c.out <- f
		if f.close != 0 {
			c.stopping = true
		}
		return
	}
	c.stopping = true
	go c.end(ClosePolicy, "room traffic limit")
}

func (c *client) sendEvent(e event.Event) {
	b, _ := json.Marshal(e)
	c.send(frame{typ: websocket.MessageText, b: b})
}

// closeAfter closes the socket once what is queued before it is sent.
func (c *client) closeAfter(code websocket.StatusCode, reason string) {
	c.send(frame{close: code, b: []byte(reason)})
}

// end closes the socket, saying why.
func (c *client) end(code websocket.StatusCode, reason string) {
	c.gone.Do(func() {
		c.m.flowMu.Lock()
		c.stopping = true
		c.releaseLocked(c.traffic.queued)
		close(c.done)
		c.m.flowMu.Unlock()
		_ = c.ws.Close(code, reason)
	})
}

func (c *client) writer(ctx context.Context) {
	t := time.NewTicker(keepAlive)
	defer t.Stop()
	for {
		var err error
		select {
		case f := <-c.out:
			c.release(len(f.b))
			if f.close != 0 {
				c.end(f.close, string(f.b))
				return
			}
			ctx, cancel := context.WithTimeout(ctx, writeWait)
			err = c.ws.Write(ctx, f.typ, f.b)
			cancel()
		case <-t.C:
			ctx, cancel := context.WithTimeout(ctx, writeWait)
			err = c.ws.Ping(ctx)
			cancel()
		case <-c.done:
			return
		}
		if err != nil {
			c.end(websocket.StatusGoingAway, "")
			return
		}
	}
}

// reader handles the page's messages until the socket ends, and says how
// to close it.
func (c *client) reader(ctx context.Context) (websocket.StatusCode, string) {
	for {
		typ, msg, err := c.ws.Read(ctx)
		if err != nil {
			return CloseNormal, "" // what the peer did wrong, the library has answered
		}
		if typ == websocket.MessageText && len(msg) > maxText {
			return CloseTooBig, "text message too large"
		}
		if !c.accept(len(msg)) {
			return ClosePolicy, "room traffic limit"
		}
		if typ == websocket.MessageBinary {
			if err := c.binary(msg); err != nil {
				return ClosePolicy, err.Error()
			}
			continue
		}
		e, err := readEvent(msg)
		if errors.Is(err, errNotJSON) {
			return CloseData, err.Error()
		}
		if err != nil {
			c.sendEvent(c.answer(e, TypeError, map[string]string{"code": "invalid", "message": err.Error()}))
			continue
		}
		c.handle(e)
	}
}

func (c *client) answer(to event.Event, typ string, data any) event.Event {
	e := newEvent(c.source, typ, data)
	if to.ID() != "" {
		e.SetExtension(extReplyTo, to.ID())
	}
	return e
}

func (c *client) fail(to event.Event, code, message string) {
	c.sendEvent(c.answer(to, TypeError, map[string]string{"code": code, "message": message}))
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

type joinData struct {
	Room     string `json:"room"`
	Invite   string `json:"invite"`
	Ticket   string `json:"ticket"`
	Resume   string `json:"resume"`
	Code     string `json:"code"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Observer bool   `json:"observer"`
}

func (c *client) handle(e event.Event) {
	m := c.m
	// Rendering a QR code does not need the manager lock.
	if e.Type() == TypeQR {

		var d struct{ Text string }
		_ = json.Unmarshal(e.Data(), &d)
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
		c.me.state = state
		out := newEvent(c.roomSource(), TypeState, nil)
		if state != nil {
			_ = out.SetData(event.ApplicationJSON, state)
		}
		out.SetExtension(extFrom, c.me.n)
		m.broadcastLocked(c.room, out)
	case TypeLink:
		c.linkLocked(e)
	case TypeMeta:
		c.metaLocked(e)
	case TypeClose:
		var d struct{ Room, Owner string }
		_ = json.Unmarshal(e.Data(), &d)
		r := m.app(c.app).rooms[d.Room]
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
	if len(e.Data()) > 0 {
		if err := json.Unmarshal(e.Data(), &d); err != nil {
			c.fail(e, "invalid", err.Error())
			return
		}
	}
	a := c.m.app(c.app)
	if len(d.Meta) > maxMeta || len(a.rooms) >= appRoomLimit || c.m.rooms >= totalRoomLimit {
		c.fail(e, "limit", "room or metadata limit reached")
		return
	}
	c.m.rooms++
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
		a.codes[r.code] = r
	}
	a.rooms[r.id] = r
	c.sendEvent(c.answer(e, TypeOpened, map[string]string{"room": r.id, "owner": r.owner, "invite": r.invite, "code": r.code}))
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
	if err := json.Unmarshal(e.Data(), &d); err != nil {
		c.fail(e, "invalid", err.Error())
		return
	}
	if c.me != nil {
		c.fail(e, "joined", "a socket is in one room; open another for another")
		return
	}
	a := c.m.app(c.app)
	var r *room
	if d.Code != "" {
		r = a.codes[readCode(d.Code)]
		if r == nil {
			c.wrongLocked(e, a)
			return
		}
	} else {
		r = a.rooms[d.Room]
	}
	if r == nil || r.closed {
		c.fail(e, "gone", "no such room")
		return
	}
	// Coming back: the same member, its place kept.
	if d.Resume != "" {
		for _, me := range r.members {
			if same(d.Resume, me.resume) {
				if me.c != nil {
					old := me.c
					old.room, old.me = nil, nil
					old.closeAfter(CloseReplaced, "connected again")
				}
				me.c, me.away = c, time.Time{}
				c.room, c.me = r, me
				r.empty = time.Time{}
				if r.leader == me.n {
					r.leaderAway = time.Time{}
				} else if r.leader == 0 && !me.observer {
					r.leader = me.n
				}
				c.welcomeLocked(e)
				c.m.membersLocked(r)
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
	case d.Code != "", same(d.Invite, r.invite), same(d.Owner, r.owner), r.open:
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
	if d.Ticket != "" {
		delete(r.tickets, d.Ticket)
	}
	me := &member{n: n, name: name, role: rl, observer: observer, resume: newID(24), c: c}
	r.members[n] = me
	a.members++
	c.m.members++
	r.empty = time.Time{}
	c.room, c.me = r, me
	if r.leader == 0 && !observer {
		r.leader = n
	}
	c.welcomeLocked(e)
	c.m.membersLocked(r)
}

func (c *client) wrongLocked(e event.Event, a *appRooms) {
	c.wrong++
	if time.Since(a.wrongAt) > time.Minute {
		a.wrong, a.wrongAt = 0, time.Now()
	}
	a.wrong++
	if c.wrong > wrongPerConn || a.wrong > wrongPerApp {
		c.fail(e, "rate", "too many wrong codes: wait a minute")
		c.closeAfter(ClosePolicy, "too many wrong codes")
		return
	}
	c.fail(e, "forbidden", "no room has that code")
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
	sort.Slice(out, func(i, j int) bool { return out[i].N < out[j].N })
	return out
}

func (c *client) welcomeLocked(e event.Event) {
	r, me := c.room, c.me
	c.sendEvent(c.answer(e, TypeWelcome, map[string]any{
		"room": r.id, "code": r.code, "meta": r.meta, "leader": r.leader, "resume": me.resume,
		"you":     memberView{N: me.n, Name: me.name, Role: me.role, Observer: me.observer, Connected: true},
		"members": r.view(),
	}))
}

// membersLocked tells everyone connected who is in the room now.
func (m *Manager) membersLocked(r *room) {
	m.broadcastLocked(r, newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeMembers, map[string]any{"members": r.view(), "leader": r.leader}))
}

// broadcastLocked sends e to every connected member.
func (m *Manager) broadcastLocked(r *room, e event.Event) {
	b, _ := json.Marshal(e)
	for _, me := range r.members {
		if me.c != nil {
			me.c.send(frame{typ: websocket.MessageText, b: b})
		}
	}
}

// targets are the members a message to `to` reaches, the sender left out.
func (r *room) targets(to string, from int) ([]*member, error) {
	switch to {
	case "", "all":
		out := []*member{}
		for _, me := range r.members {
			if me.n != from && me.c != nil {
				out = append(out, me)
			}
		}
		return out, nil
	case "leader":
		if me := r.members[r.leader]; me != nil && me.c != nil {
			return []*member{me}, nil
		}
		return nil, nil
	}
	n, err := strconv.Atoi(to)
	if err != nil {
		return nil, errors.New("to is all, leader or a member's number")
	}
	if me := r.members[n]; me != nil && me.c != nil {
		return []*member{me}, nil
	}
	return nil, nil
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
	// As it came, but for its type, its source and who sent it.
	out := e.Clone()
	out.SetExtension(extReplyTo, nil)
	out.SetType(TypeMessage)
	out.SetSource(c.roomSource() + "/members/" + strconv.Itoa(c.me.n))
	out.SetExtension(extFrom, c.me.n)
	b, _ := json.Marshal(out)
	for _, me := range to {
		me.c.send(frame{typ: websocket.MessageText, b: b})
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
	for _, me := range targets {
		if droppable && len(me.c.out) > behind {
			continue
		}
		me.c.send(frame{typ: websocket.MessageBinary, b: out})
	}
	return nil
}

type linkData struct {
	Room     string `json:"room"`
	Owner    string `json:"owner"`
	Role     string `json:"role"`
	Name     string `json:"name"`
	Observer bool   `json:"observer"`
	TTL      int    `json:"ttl"` // seconds
}

// linkLocked makes a ticket: the room's opener, or its leader, may.
func (c *client) linkLocked(e event.Event) {
	var d linkData
	_ = json.Unmarshal(e.Data(), &d)
	r := c.room
	if d.Owner != "" || r == nil {
		r = c.m.app(c.app).rooms[d.Room]
		if r == nil || !same(d.Owner, r.owner) {
			c.fail(e, "forbidden", "the room's opener or leader makes its links")
			return
		}
	} else if c.me == nil || r.leader != c.me.n {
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
	r.tickets[t] = ticket{role: rl, name: clean(d.Name, 24), observer: d.Observer, until: until}
	c.sendEvent(c.answer(e, TypeLinked, map[string]any{"room": r.id, "ticket": t, "until": until.UTC().Format(time.RFC3339)}))
}

func (c *client) metaLocked(e event.Event) {
	var d struct {
		Room  string          `json:"room"`
		Owner string          `json:"owner"`
		Meta  json.RawMessage `json:"meta"`
	}
	_ = json.Unmarshal(e.Data(), &d)
	r := c.room
	if d.Owner != "" || r == nil {
		r = c.m.app(c.app).rooms[d.Room]
		if r == nil || !same(d.Owner, r.owner) {
			c.fail(e, "forbidden", "the room's opener or leader sets its meta")
			return
		}
	} else if c.me == nil || r.leader != c.me.n {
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
	Created      string          `json:"created"`
}

func (m *Manager) listLocked(app string) []listed {
	out := []listed{}
	for _, r := range m.app(app).rooms {
		if !r.listed || r.closed {
			continue
		}
		p, w := r.counts()
		out = append(out, listed{Room: r.id, Meta: r.meta, Players: p, Watchers: w, Participants: r.participants,
			Observers: r.observers, Open: r.open, Created: r.created.UTC().Format(time.RFC3339)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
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
		m.broadcastLocked(r, newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeLeader, map[string]int{"leader": best}))
	}
}

// endLocked ends r: every member hears why, and their sockets close.
func (m *Manager) endLocked(r *room, reason string) {
	if r.closed {
		return
	}
	r.closed = true
	m.broadcastLocked(r, newEvent("/apps/"+r.app+"/rooms/"+r.id, TypeClosed, map[string]string{"reason": reason}))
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
				for _, me := range r.members {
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
