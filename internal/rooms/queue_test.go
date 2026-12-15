package rooms

import (
	"bytes"
	"testing"

	"github.com/coder/websocket"
)

func TestRoomFanoutQueue(t *testing.T) {
	m, a := &Manager{}, &appRooms{}
	r := &room{members: map[int]*member{1: {n: 1}, 2: {n: 2}, 3: {n: 3}}}
	attach := func(n int) *client {
		c := &client{m: m, group: a, room: r, me: r.members[n], out: make(chan frame, queued)}
		c.me.c = c
		return c
	}
	sender, reader := attach(1), attach(2) // member 3 is away
	for i := range behind + 2 {
		if err := sender.binary([]byte{7, 0, 1, byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	// The optional frame at the threshold still fits. The next incurs no
	// charge on the connection, the app or the whole server.
	const accepted = behind + 1
	for _, budget := range []*traffic{&reader.traffic, &a.traffic, &m.traffic} {
		if budget.queued != 4*accepted {
			t.Fatalf("queued bytes = %d, want %d", budget.queued, 4*accepted)
		}
	}
	m.membersLocked(r)
	if len(sender.out) != 1 || len(reader.out) != accepted+1 {
		t.Fatalf("server broadcast queues %d and %d", len(sender.out), len(reader.out))
	}
	for i := range accepted {
		f := <-reader.out
		if f.typ != websocket.MessageBinary || !bytes.Equal(f.b, []byte{7, 1, 1, byte(i)}) {
			t.Fatalf("wrong sender or order at %d", i)
		}
		reader.release(len(f.b))
	}
	notice, copyOfNotice := <-sender.out, <-reader.out
	if notice.typ != websocket.MessageText || copyOfNotice.typ != notice.typ || !bytes.Equal(notice.b, copyOfNotice.b) {
		t.Fatal("membership event did not reach both readers")
	}
	sender.release(len(notice.b))
	reader.release(len(copyOfNotice.b))
	if m.traffic.queued != 0 || a.traffic.queued != 0 || reader.traffic.queued != 0 || sender.traffic.queued != 0 {
		t.Fatal("drained frames still charged")
	}
}
