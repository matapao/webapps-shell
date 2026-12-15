package rooms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const origin = "https://app.example.test"

// wire is a CloudEvent in its JSON format, as a page has it.
type wire struct {
	SpecVersion     string          `json:"specversion"`
	Type            string          `json:"type"`
	Source          string          `json:"source"`
	ID              string          `json:"id"`
	DataContentType string          `json:"datacontenttype,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
	To              string          `json:"to,omitempty"`
	From            int             `json:"from,omitempty"`
	Channel         int             `json:"channel,omitempty"`
	InReplyTo       string          `json:"inreplyto,omitempty"`
}

// data is what the rooms' answers carry, as the tests read it.
type data struct {
	Room, Owner, Invite, Code, Ticket, Resume, Reason, QR string
	Leader                                                int
	You                                                   struct {
		N          int
		Name, Role string
		Observer   bool
	}
	Rooms []struct{ Room string }
	Time  int64
}

// peer is a page's socket, as a test drives it.
type peer struct {
	t  *testing.T
	ws *websocket.Conn
	n  int // ids sent
}

func serve(t *testing.T) (*Manager, string) {
	t.Helper()
	m := New(func(s string) (string, error) { return "data:image/png;base64,QR", nil })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeCurrent(w, r, "games", origin, nil)
	}))
	t.Cleanup(func() { m.Close(); srv.Close() })
	return m, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dialWith(t *testing.T, url string, protocols ...string) (*websocket.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{Subprotocols: protocols})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	return ws, err
}

func dial(t *testing.T, url string) *peer {
	t.Helper()
	ws, err := dialWith(t, url, Protocol)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(-1)
	t.Cleanup(func() { _ = ws.CloseNow() })
	return &peer{t: t, ws: ws}
}

func (p *peer) frame(typ websocket.MessageType, b []byte) {
	p.t.Helper()
	if err := p.ws.Write(p.t.Context(), typ, b); err != nil {
		p.t.Fatal(err)
	}
}

// read is the next message from the server; a close is an error, its code
// in it.
func (p *peer) read() (websocket.MessageType, []byte, error) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	return p.ws.Read(ctx)
}

func (p *peer) msg() (websocket.MessageType, []byte) {
	p.t.Helper()
	typ, b, err := p.read()
	if err != nil {
		p.t.Fatal(err)
	}
	return typ, b
}

// send is an event of typ with data, and its id.
func (p *peer) send(typ string, data any, ext ...func(*wire)) string {
	p.t.Helper()
	p.n++
	e := wire{SpecVersion: "1.0", Type: typ, Source: "/page", ID: "e" + strconv.Itoa(p.n)}
	if data != nil {
		e.Data, _ = json.Marshal(data)
	}
	for _, f := range ext {
		f(&e)
	}
	b, _ := json.Marshal(e)
	p.frame(websocket.MessageText, b)
	return e.ID
}

// next is the next event, pings skipped; one of typ, or the test fails.
func (p *peer) next(typ string) (wire, data) {
	p.t.Helper()
	op, b := p.msg()
	if op != websocket.MessageText {
		p.t.Fatalf("want %s, got a binary %q", typ, b)
	}
	var e wire
	if err := json.Unmarshal(b, &e); err != nil {
		p.t.Fatal(err)
	}
	var d data
	_ = json.Unmarshal(e.Data, &d)
	if e.Type != typ {
		p.t.Fatalf("want %s, got %s %s", typ, e.Type, e.Data)
	}
	return e, d
}

// skip reads events until one of typ.
func (p *peer) skip(typ string) data {
	p.t.Helper()
	for {
		op, b := p.msg()
		if op != websocket.MessageText {
			continue
		}
		var e wire
		_ = json.Unmarshal(b, &e)
		if e.Type == typ {
			var d data
			_ = json.Unmarshal(e.Data, &d)
			return d
		}
	}
}

// closed reads to the close and gives its code.
func (p *peer) closed() websocket.StatusCode {
	p.t.Helper()
	for {
		if _, _, err := p.read(); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}

func opened(t *testing.T, p *peer, with any) data {
	t.Helper()
	p.send(TypeOpen, with)
	_, d := p.next(TypeOpened)
	return d
}

func TestHandshake(t *testing.T) {
	_, url := serve(t)
	if ws, err := dialWith(t, url); err == nil {
		_, _, err = ws.Read(t.Context())
		if websocket.CloseStatus(err) != websocket.StatusProtocolError {
			t.Fatalf("no subprotocol: %v", err)
		}
	}
	if ws, err := dialWith(t, url, Protocol); err != nil || ws.Subprotocol() != Protocol {
		t.Fatalf("with it: %v", err)
	}
}

// Typical large messages and bursts remain possible within the budgets.
func TestBurst(t *testing.T) {
	_, addr := serve(t)
	a := dial(t, addr)
	for range 20 {
		opened(t, a, nil)
	}
	room := opened(t, a, map[string]any{"participants": 100, "observers": 100})
	a.send(TypeJoin, map[string]any{"room": room.Room, "owner": room.Owner})
	a.next(TypeWelcome)
	a.next(TypeMembers)
	b := dial(t, addr)
	b.send(TypeJoin, map[string]any{"room": room.Room, "invite": room.Invite})
	b.next(TypeWelcome)
	b.next(TypeMembers)
	a.next(TypeMembers)

	big := make([]byte, 3+(4<<20))
	big[0] = 1 // channel 1, to everyone, reliable
	a.frame(websocket.MessageBinary, big)
	if op, got := b.msg(); op != websocket.MessageBinary || len(got) != len(big) {
		t.Fatalf("big binary: %d, %d bytes", op, len(got))
	}
	// Drain each burst before the next so the slow-reader limit is
	// independent of how the sender and writer happen to be scheduled.
	for range 10 {
		for range 100 {
			a.send(TypeSend, 1)
		}
		for range 100 {
			b.next(TypeMessage)
		}
	}
}

func TestNotAnEvent(t *testing.T) {
	_, addr := serve(t)
	p := dial(t, addr)
	p.frame(websocket.MessageText, []byte(`not json`))
	if code := p.closed(); code != CloseData {
		t.Fatalf("close %d", code)
	}
	q := dial(t, addr)
	id := q.send(TypeJoin, map[string]string{}, func(e *wire) { e.SpecVersion = "0.3" })
	if e, d := q.next(TypeError); e.InReplyTo != id || d.Code != "invalid" {
		t.Fatalf("%v %v", e, d)
	}
}

func TestRoom(t *testing.T) {
	_, addr := serve(t)
	screen := dial(t, addr)
	room := opened(t, screen, map[string]any{"participants": 2, "code": true, "listed": true, "meta": map[string]string{"title": "x"}})
	code := room.Code
	if len(code) != codeLen || room.Owner == "" || room.Invite == "" {
		t.Fatalf("opened: %v", room)
	}
	id := room.Room

	// The opener joins as an observer: no lead, no place taken.
	screen.send(TypeJoin, map[string]any{"room": id, "owner": room.Owner, "role": "screen", "observer": true})
	_, w := screen.next(TypeWelcome)
	if w.Leader != 0 || w.Code != code {
		t.Fatalf("welcome: %v", w)
	}
	screen.next(TypeMembers)

	// A wrong code, then the code as a person types it.
	a := dial(t, addr)
	a.send(TypeJoin, map[string]any{"code": "00000", "role": "pad"})
	if _, d := a.next(TypeError); d.Code != "forbidden" {
		t.Fatalf("wrong code: %v", d)
	}
	a.send(TypeJoin, map[string]any{"code": strings.ToLower(code[:2]) + " " + code[2:], "role": "pad", "name": "  Ann  "})
	_, w = a.next(TypeWelcome)
	you := w.You
	if you.N != 2 || you.Name != "Ann" || w.Leader != 2 {
		t.Fatalf("a: %v", w)
	}
	resumeA := w.Resume
	a.next(TypeMembers)
	screen.next(TypeMembers)

	// No secret, no way in; the invite is one.
	b := dial(t, addr)
	b.send(TypeJoin, map[string]any{"room": id, "role": "pad"})
	if _, d := b.next(TypeError); d.Code != "forbidden" {
		t.Fatalf("no invite: %v", d)
	}
	b.send(TypeJoin, map[string]any{"room": id, "invite": room.Invite, "role": "pad", "name": "Bo"})
	b.next(TypeWelcome)
	b.next(TypeMembers)
	a.next(TypeMembers)
	screen.next(TypeMembers)

	// The room has two places: a third participant watches.
	c := dial(t, addr)
	c.send(TypeJoin, map[string]any{"room": id, "invite": room.Invite, "role": "pad"})
	if _, w := c.next(TypeWelcome); !w.You.Observer {
		t.Fatalf("third: %v", w)
	}
	c.next(TypeMembers)
	for _, p := range []*peer{a, b, screen} {
		p.next(TypeMembers)
	}

	// To everyone but its sender, to the leader, to one member.
	b.send(TypeSend, map[string]int{"x": 1}, func(e *wire) { e.Channel = 7; e.InReplyTo = "pending" })
	for _, p := range []*peer{a, c, screen} {
		if e, _ := p.next(TypeMessage); e.From != 3 || e.Channel != 7 || e.InReplyTo != "" || string(e.Data) != `{"x":1}` {
			t.Fatalf("to all: %+v", e)
		}
	}
	b.send(TypeSend, "hi", func(e *wire) { e.To = "leader" })
	if e, _ := a.next(TypeMessage); string(e.Data) != `"hi"` || e.To != "leader" {
		t.Fatalf("to leader: %+v", e)
	}
	a.send(TypeSend, 5, func(e *wire) { e.To = "1" })
	if e, _ := screen.next(TypeMessage); e.From != 2 || string(e.Data) != "5" {
		t.Fatalf("to one: %+v", e)
	}
	a.send(TypeSend, 5, func(e *wire) { e.To = "everyone" })
	if _, d := a.next(TypeError); d.Code != "invalid" {
		t.Fatalf("bad to: %v", d)
	}

	// Binary: channel, whom for, flags; the sender's number put in on the way.
	b.frame(websocket.MessageBinary, []byte{3, 255, 0, 0xAA, 0xBB})
	if op, got := a.msg(); op != websocket.MessageBinary || string(got) != string([]byte{3, 3, 0, 0xAA, 0xBB}) {
		t.Fatalf("binary: %d %v", op, got)
	}
	a.frame(websocket.MessageBinary, []byte{1, 0, 1, 9})
	for _, p := range []*peer{b, c, screen} {
		if op, got := p.msg(); op != websocket.MessageBinary || got[1] != 2 || got[2] != 1 || got[3] != 9 {
			t.Fatalf("binary to all: %d %v", op, got)
		}
	}

	// State: everyone hears it, and members shows it.
	a.send(TypeState, map[string]int{"score": 3})
	for _, p := range []*peer{a, b, c, screen} {
		if e, _ := p.next(TypeState); e.From != 2 || string(e.Data) != `{"score":3}` {
			t.Fatalf("state: %+v", e)
		}
	}

	// The list.
	lister := dial(t, addr)
	lister.send(TypeList, nil)
	if _, d := lister.next(TypeRooms); len(d.Rooms) != 1 {
		t.Fatalf("list: %v", d)
	}

	// The leader goes: its place is kept, then handed on.
	_ = a.ws.CloseNow()
	_ = b.skip(TypeMembers)
	b.send(TypeJoin, map[string]any{"room": id, "invite": room.Invite})
	if _, d := b.next(TypeError); d.Code != "joined" {
		t.Fatalf("second join: %v", d)
	}

	// It comes back with its resume: the same member.
	a2 := dial(t, addr)
	a2.send(TypeJoin, map[string]any{"room": id, "resume": resumeA})
	if _, w := a2.next(TypeWelcome); w.You.N != 2 || w.Leader != 2 {
		t.Fatalf("resume: %v", w)
	}

	// Connected again elsewhere: the first socket is replaced.
	a3 := dial(t, addr)
	a3.send(TypeJoin, map[string]any{"room": id, "resume": resumeA})
	a3.next(TypeWelcome)
	if code := a2.closed(); code != CloseReplaced {
		t.Fatalf("replaced: %d", code)
	}

	// Only the opener ends it; everyone hears why.
	b.send(TypeClose, map[string]string{"room": id, "owner": "wrong"})
	if d := b.skip(TypeError); d.Code != "forbidden" {
		t.Fatalf("close: %v", d)
	}
	lister.send(TypeClose, map[string]string{"room": id, "owner": room.Owner})
	lister.next(TypeOK)
	for _, p := range []*peer{a3, b, c, screen} {
		if d := p.skip(TypeClosed); d.Reason != "closed" {
			t.Fatalf("closed: %v", d)
		}
		if code := p.closed(); code != CloseRoomEnded {
			t.Fatalf("ended: %d", code)
		}
	}
}

func TestLeaderHandsOn(t *testing.T) {
	m, addr := serve(t)
	a := dial(t, addr)
	room := opened(t, a, map[string]any{"open": true})
	id := room.Room
	a.send(TypeJoin, map[string]any{"room": id})
	a.next(TypeWelcome)
	b := dial(t, addr)
	b.send(TypeJoin, map[string]any{"room": id})
	b.next(TypeWelcome)
	_ = a.ws.CloseNow()
	b.next(TypeMembers) // both online
	b.next(TypeMembers) // a went away
	// The leader's grace, past.
	m.mu.Lock()
	r := m.apps["games"].rooms[id]
	if r.leaderAway.IsZero() {
		m.mu.Unlock()
		t.Fatal("leader should be away")
	}
	r.leaderAway = time.Now().Add(-leaderGrace - time.Second)
	m.mu.Unlock()
	if d := b.skip(TypeLeader); d.Leader != 2 {
		t.Fatalf("leader: %v", d)
	}
}

func TestTickets(t *testing.T) {
	_, addr := serve(t)
	host := dial(t, addr)
	room := opened(t, host, nil)
	id := room.Room

	// Anyone but the opener or the leader is refused a link.
	other := dial(t, addr)
	other.send(TypeLink, map[string]any{"room": id, "owner": "nope", "role": "pad"})
	if _, d := other.next(TypeError); d.Code != "forbidden" {
		t.Fatalf("link: %v", d)
	}
	host.send(TypeLink, map[string]any{"room": id, "owner": room.Owner, "role": "pad", "name": "Seat 2", "ttl": 60})
	_, d := host.next(TypeLinked)
	ticket := d.Ticket

	p := dial(t, addr)
	p.send(TypeJoin, map[string]any{"room": id, "ticket": ticket, "role": "screen"})
	if _, w := p.next(TypeWelcome); w.You.Role != "pad" || w.You.Name != "Seat 2" {
		t.Fatalf("ticket: %v", w)
	}
	q := dial(t, addr)
	q.send(TypeJoin, map[string]any{"room": id, "ticket": ticket})
	if _, d := q.next(TypeError); d.Code != "expired" {
		t.Fatalf("ticket twice: %v", d)
	}

	// The rooms' clock.
	q.send(TypeTime, nil)
	if _, d := q.next(TypeTime); d.Time < time.Now().Add(-time.Minute).UnixMilli() {
		t.Fatalf("time: %v", d.Time)
	}

	// A QR code of this app's own links alone.
	q.send(TypeQR, map[string]string{"text": origin + "/#webapps.room=" + id})
	if _, d := q.next(TypeQRCode); d.QR == "" {
		t.Fatalf("qr: %v", d)
	}
	q.send(TypeQR, map[string]string{"text": "https://elsewhere.example/"})
	if _, d := q.next(TypeError); d.Code != "invalid" {
		t.Fatalf("qr elsewhere: %v", d)
	}
}

func TestWrongCodes(t *testing.T) {
	m, addr := serve(t)
	p := dial(t, addr)
	p.send(TypeSend, 1)
	if _, d := p.next(TypeError); d.Code != "not-joined" {
		t.Fatalf("send: %v", d)
	}

	// Wrong codes: a socket gets a few.
	p.send(TypeOpen, map[string]bool{"code": true})
	_, opened := p.next(TypeOpened)
	q := dial(t, addr)
	for range wrongPerConn {
		q.send(TypeJoin, map[string]string{"code": "unknown"})
		q.next(TypeError)
	}
	byCode := map[string]string{"code": opened.Code}
	q.send(TypeJoin, byCode)
	if _, d := q.next(TypeError); d.Code != "rate" {
		t.Fatalf("rate: %v", d)
	}
	if code := q.closed(); code != ClosePolicy {
		t.Fatalf("closed: %d", code)
	}

	// At the app limit even a new socket waits, but invites still work.
	m.mu.Lock()
	a := m.app("games")
	a.wrong, a.wrongAt = wrongPerApp, time.Now()
	m.mu.Unlock()
	fresh := dial(t, addr)
	fresh.send(TypeJoin, byCode)
	if _, d := fresh.next(TypeError); d.Code != "rate" {
		t.Fatalf("app limit: %v", d)
	}
	p.send(TypeJoin, map[string]string{"room": opened.Room, "invite": opened.Invite})
	p.next(TypeWelcome)

	m.mu.Lock()
	a.wrongAt = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	after := dial(t, addr)
	after.send(TypeJoin, byCode)
	after.next(TypeWelcome)
}

// TestDroppable: a droppable binary message skips a reader already behind,
// and a reliable one never does.
func TestDroppable(t *testing.T) {
	r := &room{members: map[int]*member{}}
	m := &Manager{}
	a := &appRooms{}
	reader := func(n, waiting int) *client {
		c := &client{m: m, group: a, out: make(chan frame, queued), done: make(chan struct{})}
		for range waiting {
			c.out <- frame{}
		}
		r.members[n] = &member{n: n, c: c}
		return c
	}
	sender := reader(1, 0)
	sender.room, sender.me = r, r.members[1]
	slow, fast := reader(2, behind+1), reader(3, 0)
	for _, flags := range []byte{1, 0} {
		if err := sender.binary([]byte{4, 0, flags, 9}); err != nil {
			t.Fatal(err)
		}
	}
	if len(slow.out) != behind+2 || len(fast.out) != 2 {
		t.Fatalf("behind: %d, keeping up: %d", len(slow.out), len(fast.out))
	}
	if err := sender.binary([]byte{4, 0}); err == nil {
		t.Fatal("a message without its flags")
	}
}

func TestShutdownUnjoined(t *testing.T) {
	m, addr := serve(t)
	p := dial(t, addr)
	p.send(TypeTime, nil)
	p.next(TypeTime)
	m.Close()
	if _, _, err := p.read(); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown left an unjoined socket open: %v", err)
	}
}

func TestOnlyOnlineParticipantsLead(t *testing.T) {
	m, addr := serve(t)
	p := dial(t, addr)
	d := opened(t, p, map[string]any{"open": true})
	m.mu.Lock()
	r := m.apps["games"].rooms[d.Room]
	r.members[1] = &member{n: 1, away: time.Now()}
	r.leader = 1
	r.leaderAway = time.Now().Add(-2 * leaderGrace)
	m.members++
	m.apps["games"].members++
	m.electLocked(r)
	next := r.leader
	m.mu.Unlock()
	if next != 0 {
		t.Fatalf("elected offline member %d", next)
	}
	p.send(TypeJoin, map[string]string{"room": d.Room})
	if _, welcome := p.next(TypeWelcome); welcome.Leader != welcome.You.N {
		t.Fatal("online participant did not take the lead")
	}
}

func TestRoomBudgets(t *testing.T) {
	m, addr := serve(t)
	p := dial(t, addr)
	r := opened(t, p, map[string]any{"open": true})
	p.send(TypeJoin, map[string]string{"room": r.Room})
	p.next(TypeWelcome)
	p.next(TypeMembers)
	for _, kind := range []string{TypeOpen, TypeState, TypeMeta} {
		p.send(kind, map[string]string{"meta": strings.Repeat("x", maxState+1)})
		if _, d := p.next(TypeError); d.Code != "limit" {
			t.Fatalf("%s: %v", kind, d)
		}
	}
	m.mu.Lock()
	a := m.apps["games"]
	for i := range maxTickets {
		a.rooms[r.Room].tickets[strconv.Itoa(i)] = ticket{until: time.Now().Add(time.Minute)}
	}
	m.mu.Unlock()
	p.send(TypeLink, nil)
	if _, d := p.next(TypeError); d.Code != "limit" {
		t.Fatal("ticket limit")
	}
	for i := 1; i < appRoomLimit; i++ {
		opened(t, p, nil)
	}
	p.send(TypeOpen, nil)
	if _, d := p.next(TypeError); d.Code != "limit" {
		t.Fatal("room limit")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { m.ServeCurrent(w, r, "second", origin, nil) }))
	defer other.Close()
	opened(t, dial(t, "ws"+strings.TrimPrefix(other.URL, "http")), nil)
}

func TestRoomTraffic(t *testing.T) {
	m := &Manager{}
	a := &appRooms{}
	c := &client{m: m, group: a}
	if !c.charge(maxFrame, maxFrame) || c.charge(maxFrame, maxFrame) {
		t.Fatal("queue bytes limit")
	}
	c.release(maxFrame)
	if !c.charge(maxFrame, maxFrame) {
		t.Fatal("released bytes not available")
	}
	a.traffic.count = 2048 * 4
	if c.accept(1) {
		t.Fatal("app rate")
	}
	sibling := &client{m: m, group: &appRooms{}}
	if !sibling.accept(1) {
		t.Fatal("one app blocked another")
	}
	m.traffic.count = 2048 * 16
	if sibling.accept(1) {
		t.Fatal("global rate")
	}
}

func TestFullRoomPreservesTicket(t *testing.T) {
	m := New(nil)
	defer m.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.app("fixture")
	r := &room{id: "room", app: "fixture", participants: 1, observers: 0, members: map[int]*member{1: {n: 1, away: time.Now()}}, tickets: map[string]ticket{"link": {until: time.Now().Add(time.Minute)}}}
	a.rooms[r.id] = r
	a.members, m.members, m.rooms = 1, 1, 1
	c := &client{m: m, app: r.app, group: a, out: make(chan frame, queued), done: make(chan struct{}), source: "/test"}
	c.joinLocked(newEvent("/test", TypeJoin, map[string]string{"room": r.id, "ticket": "link"}))
	if c.me != nil {
		t.Fatal("fixture should have no capacity")
	}
	if len(r.tickets) == 0 {
		t.Error("failed join consumed the ticket")
	}
}

func TestSharedTrafficLimit(t *testing.T) {
	for _, limit := range []string{"queued", "rate", "droppable", "text", "state"} {
		t.Run(limit, func(t *testing.T) {
			m := &Manager{apps: map[string]*appRooms{}}
			a := m.app("test")
			r := &room{app: "test", id: "one", members: map[int]*member{}}
			for n := 1; n <= 9; n++ {
				c := &client{m: m, group: a, app: r.app, room: r, out: make(chan frame, queued), done: make(chan struct{}), source: "/test"}
				c.gone.Do(func() {}) // No real socket in this fixture.
				c.me = &member{n: n, c: c}
				r.members[n] = c.me
			}
			sender := r.members[1].c
			msg := []byte{0, 0, 0}
			if limit == "queued" || limit == "droppable" {
				// Eight copies are just over the app's 32 MiB queue.
				msg = make([]byte, (4<<20)+3)
				if limit == "droppable" {
					msg[2] = 1
				}
			} else {
				m.traffic = traffic{since: time.Now(), count: 2048*16 - 4}
			}
			if !sender.accept(len(msg)) {
				t.Fatal("inbound message should fit")
			}
			switch limit {
			case "text":
				sender.handle(newEvent("/test", TypeSend, 1))
			case "state":
				sender.handle(newEvent("/test", TypeState, 1))
				if sender.me.state != nil {
					t.Error("kept a state whose update didn't fit")
				}
			default:
				err := sender.binary(msg)
				if (err != nil) != (limit != "droppable") {
					t.Errorf("binary send: %v", err)
				}
			}
			for n, me := range r.members {
				if me.c.stopping {
					t.Errorf("member %d disconnected over a shared limit", n)
				}
				if me.c != sender && len(me.c.out) > 0 {
					t.Errorf("partial broadcast to member %d", n)
				}
			}
			if limit == "text" || limit == "state" {
				if len(sender.out) != 1 || !strings.Contains(string((<-sender.out).b), TypeError) {
					t.Error("no refusal sent to sender")
				}
			} else if m.traffic.queued != 0 || a.traffic.queued != 0 {
				t.Error("charged bytes for an unsent broadcast")
			}
		})
	}
}

func TestMembershipBackpressure(t *testing.T) {
	m := &Manager{}
	a := &appRooms{traffic: traffic{since: time.Now(), count: 2048 * 4}}
	c := &client{m: m, group: a, out: make(chan frame, 1)}
	r := &room{app: "test", id: "one", members: map[int]*member{1: {n: 1, c: c}}}
	m.membersLocked(r)
	if !c.refresh || c.stopping || len(c.out) != 0 {
		t.Fatal("a shared limit should defer a membership update")
	}
	a.traffic = traffic{}
	r.leader = 1
	m.notifyLocked([]*client{c}, r.snapshot())
	if c.refresh || len(c.out) != 1 {
		t.Fatal("the deferred update wasn't delivered")
	}
	// A droppable frame must leave the waiting update intact.
	if !m.fanout([]*client{c}, frame{b: []byte("stream")}, true) || c.stopping {
		t.Fatal("a full queue closed the reader over a droppable frame")
	}
	f := <-c.out
	if !strings.Contains(string(f.b), `"leader":1`) || m.traffic.queued != len(f.b) {
		t.Fatal("queued a stale membership update or charged for a dropped frame")
	}
}

func TestJoinRoomAndCodeAgree(t *testing.T) {
	_, addr := serve(t)
	host := dial(t, addr)
	a := opened(t, host, map[string]bool{"code": true})
	b := opened(t, host, map[string]bool{"code": true})
	for name, payload := range map[string]any{
		"conflicting": map[string]string{"room": a.Room, "code": b.Code},
		"duplicate":   map[string]string{"Room": a.Room, "room": b.Room, "code": b.Code},
		"number":      map[string]any{"room": 123, "code": b.Code},
		"null":        map[string]any{"room": nil, "code": b.Code},
		"empty":       map[string]string{"room": "", "code": b.Code},
	} {
		t.Run(name, func(t *testing.T) {
			p := dial(t, addr)
			id := p.send(TypeJoin, payload)
			if e, d := p.next(TypeError); e.InReplyTo != id || d.Code != "invalid" {
				t.Fatalf("ambiguous join: %v", d)
			}
		})
	}
	p := dial(t, addr)
	p.send(TypeJoin, map[string]string{"room": b.Room, "code": strings.ToLower(b.Code)})
	if _, d := p.next(TypeWelcome); d.Room != b.Room || d.You.N != 1 {
		t.Fatal("valid join failed or an invalid one took a place")
	}
}

func TestInvalidRoomCommands(t *testing.T) {
	m, addr := serve(t)
	p := dial(t, addr)
	info := opened(t, p, map[string]any{"open": true, "meta": 1})
	p.send(TypeJoin, map[string]string{"room": info.Room})
	p.next(TypeWelcome)
	p.next(TypeMembers)
	for _, tc := range []struct {
		kind    string
		payload any
	}{
		{TypeLink, map[string]any{"observer": "true", "ttl": 1.5}},
		{TypeLink, map[string]any{"room": nil}},
		{TypeMeta, map[string]any{}},
		{TypeMeta, map[string]any{"room": "", "meta": 2}},
		{TypeMeta, "not an object"},
		{TypeMeta, map[string]any{"owner": true, "meta": 2}},
		{TypeClose, map[string]any{"room": info.Room, "owner": false}},
	} {
		id := p.send(tc.kind, tc.payload)
		if e, d := p.next(TypeError); e.InReplyTo != id || d.Code != "invalid" {
			t.Fatalf("%s: %+v", tc.kind, d)
		}
	}
	m.mu.Lock()
	r := m.apps["games"].rooms[info.Room]
	if r == nil || len(r.tickets) != 0 || string(r.meta) != "1" {
		t.Error("invalid command changed room state")
	}
	m.mu.Unlock()
	// Links need no options. An explicit null clears metadata.
	p.send(TypeLink, nil)
	p.next(TypeLinked)
	p.send(TypeMeta, map[string]any{"meta": nil})
	p.next(TypeOK)
}

func TestRoomOrder(t *testing.T) {
	m := &Manager{apps: map[string]*appRooms{}}
	a := m.app("games")
	for i := range 16 {
		id := strconv.Itoa(i)
		a.rooms[id] = &room{id: id, listed: true, created: time.Unix(10, int64(i))}
	}
	for i, v := range m.listLocked("games") {
		if v.Room != strconv.Itoa(15-i) {
			t.Fatalf("room %d is %s, want newest first", i, v.Room)
		}
	}
}

func TestJoinBackpressurePreservesTicket(t *testing.T) {
	m := &Manager{apps: map[string]*appRooms{}}
	a := m.app("fixture")
	a.traffic = traffic{since: time.Now(), queued: 32 << 20}
	r := &room{id: "room", app: "fixture", participants: 1, members: map[int]*member{}, tickets: map[string]ticket{"link": {until: time.Now().Add(time.Minute)}}}
	a.rooms[r.id] = r
	c := &client{m: m, app: r.app, group: a, out: make(chan frame, queued), done: make(chan struct{}), source: "/test"}
	c.gone.Do(func() {})
	c.joinLocked(newEvent("/test", TypeJoin, map[string]string{"room": r.id, "ticket": "link"}))
	if c.me != nil || len(r.tickets) != 1 || m.members != 0 || a.members != 0 || r.leader != 0 {
		t.Fatal("queued no welcome but consumed the place or ticket")
	}
	old := &client{m: m, group: a, room: r, out: make(chan frame, 1)}
	old.me = &member{n: 1, c: old, resume: "held"}
	r.members[1], r.leader = old.me, 1
	c.joinLocked(newEvent("/test", TypeJoin, map[string]string{"room": r.id, "resume": "held"}))
	if c.me != nil || r.members[1].c != old || old.room != r || len(old.out) != 0 {
		t.Fatal("failed resume displaced the current connection")
	}
}

func TestRoomAddressIsLossless(t *testing.T) {
	const attrs = `"specversion":"1.0","type":"webapps.room.send","id":"one","source":"/"`
	for _, field := range []string{
		`"to":null`, `"to":""`, `"to":1.5`, `"channel":null`, `"channel":1.5`, `"channel":"1.5"`,
		`"to":"1","to":"all"`, `"TO":"1","to":"all"`, `"to":"1","t\u006f":"leader"`,
		`"channel":1,"Channel":"2"`, `"channel":"1","channel":2`,
	} {
		_, err := readEvent([]byte(`{` + field + `,` + attrs + `}`))
		if err == nil {
			t.Errorf("accepted ambiguous %s", field)
		}
	}
	const data = `{"to":"leader","TO":"all","channel":0.5,"id":9007199254740993}`
	for fields, want := range map[string]string{
		"": "", `"to":2,"channel":0,`: "2", `"TO":"le\u0061der","channel":"255",`: "leader",
	} {
		e, err := readEvent([]byte(`{` + attrs + `,` + fields + `"data":` + data + `}`))
		if err != nil || toOf(e) != want || string(e.Data()) != data {
			t.Errorf("changed address or app data for %s: %v", fields, err)
		}
	}
	r := &room{}
	for _, to := range []string{"-1", "0", "254", "255"} {
		if _, err := r.targets(to, 1); err == nil {
			t.Errorf("accepted member %s", to)
		}
	}
}
