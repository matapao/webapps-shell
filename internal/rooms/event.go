package rooms

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/cloudevents/sdk-go/v2/types"
)

// Pages exchange CloudEvents 1.0 in JSON. The rooms inspect these extensions
// and pass the app's own message data through unchanged.
const (
	extTo      = "to"        // where a message goes: all, leader, or a member's number
	extFrom    = "from"      // the member who sent it
	extChannel = "channel"   // 0 to 255, the app's
	extReplyTo = "inreplyto" // the event an answer answers
)

// The types a page sends.
const (
	TypeOpen  = "webapps.room.open"  // open a room: its sizes, code, listing, meta
	TypeJoin  = "webapps.room.join"  // join one: by invite, ticket, code, resume, or open
	TypeSend  = "webapps.room.send"  // a message, to all, the leader or one member
	TypeState = "webapps.room.state" // this member's state, kept while the room lives
	TypeLink  = "webapps.room.link"  // a ticket to join, for a link or a QR
	TypeMeta  = "webapps.room.meta"  // the room's meta, as its list shows it
	TypeList  = "webapps.room.list"  // the app's listed rooms
	TypeClose = "webapps.room.close" // end a room
	TypeLeave = "webapps.room.leave" // leave it
	TypeQR    = "webapps.qr"         // a QR code of a link of this app's own
	TypeTime  = "webapps.time"       // the rooms' clock, in ms since the epoch, as {time}
)

// The types a page hears.
const (
	TypeOpened  = "webapps.room.opened"
	TypeWelcome = "webapps.room.welcome"
	TypeMessage = "webapps.room.message"
	TypeMembers = "webapps.room.members"
	TypeLeader  = "webapps.room.leader"
	TypeLinked  = "webapps.room.linked"
	TypeRooms   = "webapps.room.rooms"
	TypeClosed  = "webapps.room.closed"
	TypeError   = "webapps.room.error"
	TypeOK      = "webapps.room.ok"
	TypeQRCode  = "webapps.qrcode"
)

// newID is a random id, hex.
func newID(bytes int) string {
	b := make([]byte, bytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// newEvent is one the rooms send: from source, of type, with data as JSON.
func newEvent(source, typ string, data any) event.Event {
	e := event.New()
	e.SetID(newID(8))
	e.SetSource(source)
	e.SetType(typ)
	e.SetTime(time.Now())
	if data != nil {
		_ = e.SetData(event.ApplicationJSON, data)
	}
	return e
}

// errNotJSON: what came isn't a CloudEvent in its JSON format at all.
var errNotJSON = errors.New("not a CloudEvent in JSON")

// readEvent is a page's event: errNotJSON if it is none, another error if it
// is one the rooms can't take.
func readEvent(b []byte) (event.Event, error) {
	var e event.Event
	if err := json.Unmarshal(b, &e); err != nil {
		return e, errNotJSON
	}
	if e.SpecVersion() != event.CloudEventsVersionV1 {
		return e, errors.New("specversion must be 1.0")
	}
	if err := e.Validate(); err != nil {
		return e, err
	}
	if len(e.ID()) > 128 || len(e.Source()) > 512 {
		return e, errors.New("id or source too long")
	}
	// The CloudEvents SDK drops null extensions and truncates fractional
	// numbers. A destination must never change to another member or to all.
	var address struct{ To, Channel addressField }
	if e.Type() == TypeSend {
		if err := json.Unmarshal(b, &address); err != nil {
			return e, err
		}
		if string(address.To) != toOf(e) {
			return e, errors.New("invalid recipient")
		}
	}
	if v, ok := e.Extensions()[extChannel]; ok || address.Channel != "" {
		ch, _ := types.Format(v)
		if _, err := strconv.ParseUint(ch, 10, 8); err != nil || address.Channel != "" && string(address.Channel) != ch {
			return e, errors.New("channel is 0 to 255")
		}
	}
	return e, nil
}

// encoding/json matches the SDK's case-insensitive extension names. Reject
// repeated fields on the envelope without imposing rules on the app's data.
type addressField string

func (a *addressField) UnmarshalJSON(raw []byte) error {
	if *a != "" || string(raw) == `""` {
		return errors.New("empty or repeated room address field")
	}
	if raw[0] == '"' {
		return json.Unmarshal(raw, (*string)(a))
	}
	*a = addressField(raw) // preserve number spelling for comparison with the SDK
	return nil
}

// toOf is where an event goes, as text: "" for everyone.
func toOf(e event.Event) string {
	v, ok := e.Extensions()[extTo]
	if !ok {
		return ""
	}
	s, _ := types.Format(v)
	return s
}

// jsonData is an event's data when it is JSON, nil if it has none.
func jsonData(e event.Event) (json.RawMessage, error) {
	b := e.Data()
	if len(b) == 0 {
		return nil, nil
	}
	if e.DataBase64 || !json.Valid(b) {
		return nil, errors.New("data must be JSON")
	}
	return b, nil
}
