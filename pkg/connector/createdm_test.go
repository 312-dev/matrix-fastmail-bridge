package connector

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/provisionutil"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// selfNotes puts n notes to self in Fastmail, one an hour, oldest first.
func selfNotes(fm *fakeMail, n int) {
	for i := 0; i < n; i++ {
		e := mkEmail(fmt.Sprintf("N%03d", i), fmt.Sprintf("TN%03d", i), "me@example.org", []string{"me@example.org"}, nil)
		e.ReceivedAt = t0.Add(time.Duration(i) * time.Hour)
		e.TextBody = []jmap.BodyPart{{PartID: "1", Type: "text/plain"}}
		e.BodyValues = map[string]jmap.BodyValue{"1": {Value: fmt.Sprintf("note %d", i)}}
		fm.addEmail(e)
	}
}

// createDM makes the call Seam's New Chat makes, in the background, and
// returns a channel with its result.
func createDM(tb *testBridge, identifier string) <-chan *provisionutil.RespResolveIdentifier {
	done := make(chan *provisionutil.RespResolveIdentifier, 1)
	go func() {
		resp, err := provisionutil.ResolveIdentifier(tb.br.Log.WithContext(context.Background()), tb.login, identifier, true)
		if err != nil {
			tb.logs.dump(tb.t)
			tb.t.Errorf("create_dm: %v", err)
		}
		done <- resp
	}()
	return done
}

// New Chat answers once the room exists; history follows. Found live
// 2026-12-06: a note-to-self create_dm answered after 12 s, the length of
// its forward backfill, with Seam blocked on "Loading..." the whole time.
func TestCreateDMAnswersBeforeHistory(t *testing.T) {
	tb := newTestBridge(t, nil, nil)
	selfNotes(tb.mail.fakeMail, 5)
	tb.mail.shut()

	var resp *provisionutil.RespResolveIdentifier
	answer := createDM(tb, "me@example.org")
	select {
	case resp = <-answer:
	case <-time.After(2 * time.Second):
		tb.mail.open()
		<-answer
		t.Fatalf("create_dm did not answer while the history query was still running (%d messages sent once it was let through)",
			len(tb.hs.messages(tb.hs.rooms[0])))
	}
	if resp.DMRoomID == "" || !resp.JustCreated {
		t.Fatalf("create_dm response %+v", resp)
	}
	room := resp.DMRoomID
	if got := tb.hs.messages(room); len(got) != 0 {
		t.Fatalf("%d messages sent before create_dm answered", len(got))
	}
	// Found live 2026-12-06: a create_dm room had no capabilities state;
	// it was sent only by the connect sweep and after bridged mail.
	if n := tb.stateEvents(room, capabilitiesStateType); n != 1 {
		t.Errorf("%d capabilities state events when create_dm answered, want 1", n)
	}
	if n := tb.stateEvents(room, identifiersStateType); n != 1 {
		t.Errorf("%d identifiers state events when create_dm answered, want 1", n)
	}

	// The history query is still waiting; once Fastmail answers, the notes
	// arrive oldest first with their own times.
	<-tb.mail.waiting
	tb.mail.open()
	waitFor(t, "history to fill the room", func() bool { return len(tb.hs.messages(room)) == 5 })
	for i, m := range tb.hs.messages(room) {
		if want := t0.Add(time.Duration(i) * time.Hour); !m.Timestamp.Equal(want) {
			t.Errorf("message %d at %v, want %v", i, m.Timestamp, want)
		}
		if body := m.Content.AsMessage().Body; !strings.HasSuffix(body, fmt.Sprintf("note %d", i)) {
			t.Errorf("message %d body %q", i, body)
		}
	}
	waitFor(t, "the pending history mark to clear", func() bool { return !tb.historyPending(t, room) })
	if n := tb.stateEvents(room, capabilitiesStateType); n != 1 {
		t.Errorf("%d capabilities state events after history, want 1", n)
	}
}

func (tb *testBridge) stateEvents(room id.RoomID, t event.Type) int {
	n := 0
	for _, e := range tb.hs.sent() {
		if e.Room == room && e.Type == t {
			n++
		}
	}
	return n
}

func (tb *testBridge) historyPending(t *testing.T, room id.RoomID) bool {
	t.Helper()
	// Read as saved, so the mark is known to survive a restart.
	row, err := tb.br.DB.Portal.GetByMXID(context.Background(), room)
	if err != nil || row == nil {
		t.Fatalf("portal for %s: %v", room, err)
	}
	return row.Metadata.(*PortalMetadata).HistoryPending
}

// A message the user sends as soon as New Chat answers waits behind the
// room's history: the history goes out first, every email of it older than
// the message, and the message then gets its send controls and its pending
// state and answers the newest note.
func TestFirstMessageWaitsBehindHistory(t *testing.T) {
	ctx := context.Background()
	tb := newTestBridge(t, nil, nil)
	selfNotes(tb.mail.fakeMail, 5)
	tb.mail.shut()
	resp := <-createDM(tb, "me@example.org")
	room := resp.DMRoomID

	// Typed the moment New Chat answers.
	typed := time.Now()
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: "first line"}
	userEvt := &event.Event{
		ID: "$typed", Sender: "@me:example.org", RoomID: room, Timestamp: typed.UnixMilli(),
		Type: event.EventMessage, Content: event.Content{Parsed: content, Raw: map[string]any{}},
	}
	tb.br.QueueMatrixEvent(tb.br.Log.WithContext(ctx), userEvt)
	time.Sleep(50 * time.Millisecond)
	for _, e := range tb.hs.sent() {
		if e.Room == room && (e.Type == event.EventReaction || e.Type == pendingStateType) {
			t.Fatalf("message handled before its room's history: %s", e.Type.Type)
		}
	}

	<-tb.mail.waiting
	tb.mail.open()
	waitFor(t, "the waiting message's pending state", func() bool {
		for _, e := range tb.hs.sent() {
			if e.Room == room && e.Type == pendingStateType {
				return true
			}
		}
		return false
	})
	lastHistory, firstControl := -1, -1
	for i, e := range tb.hs.sent() {
		if e.Room != room {
			continue
		}
		switch e.Type {
		case event.EventMessage:
			lastHistory = i
			if !e.Timestamp.Before(typed) {
				t.Errorf("history at %v is not older than the message typed at %v", e.Timestamp, typed)
			}
		case event.EventReaction, pendingStateType:
			if firstControl < 0 {
				firstControl = i
			}
		}
	}
	if n := len(tb.hs.messages(room)); n != 5 {
		t.Fatalf("%d history messages, want 5", n)
	}
	if firstControl < lastHistory {
		t.Errorf("send controls (event %d) went out before the end of history (event %d)", firstControl, lastHistory)
	}

	// Sent now, it continues the newest note's thread.
	portal, _ := tb.br.GetPortalByMXID(ctx, room)
	if !tb.c.pending.sendNow(ctx, portal.PortalKey) {
		t.Fatal("no waiting email to send")
	}
	waitFor(t, "the email to be sent", func() bool {
		tb.mail.mu.Lock()
		defer tb.mail.mu.Unlock()
		return len(tb.mail.sent) == 1
	})
	tb.mail.mu.Lock()
	d := tb.mail.sent[0]
	tb.mail.mu.Unlock()
	if len(d.InReplyTo) != 1 || d.InReplyTo[0] != "N004@example.com" {
		t.Errorf("first message answers %v, want the newest note", d.InReplyTo)
	}
}

// New Chat with no mail yet still makes the room, empty, since the user is
// about to write; the history mark clears with nothing sent.
func TestCreateDMWithoutHistory(t *testing.T) {
	tb := newTestBridge(t, nil, nil)
	resp := <-createDM(tb, "bob@example.net")
	if resp.DMRoomID == "" {
		t.Fatalf("no room: %+v", resp)
	}
	waitFor(t, "the pending history mark to clear", func() bool { return !tb.historyPending(t, resp.DMRoomID) })
	if n := len(tb.hs.messages(resp.DMRoomID)); n != 0 {
		t.Errorf("%d messages in a room with no mail", n)
	}
	if n := tb.stateEvents(resp.DMRoomID, capabilitiesStateType); n != 1 {
		t.Errorf("%d capabilities state events in a room with no mail, want 1", n)
	}
	if again := <-createDM(tb, "bob@example.net"); again.DMRoomID != resp.DMRoomID || again.JustCreated {
		t.Errorf("second create_dm %+v, want the same room", again)
	}
}

// A bridge that stops after New Chat answered but before the history was
// sent sends it at the next connect.
func TestHistoryResumesAfterRestart(t *testing.T) {
	raw, err := dbutil.NewWithDialect(":memory:", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	raw.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })

	before := newTestBridge(t, raw, nil)
	// The resync is lost, as when the bridge stops before handling it.
	before.c.queue = func(bridgev2.RemoteEvent) {}
	resp := <-createDM(before, "me@example.org")
	if !before.historyPending(t, resp.DMRoomID) {
		t.Fatal("room not marked as waiting for history")
	}

	after := newTestBridge(t, raw, nil)
	selfNotes(after.mail.fakeMail, 3)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	after.br.BackgroundCtx = ctx
	after.c.Connect(ctx)
	t.Cleanup(after.c.Disconnect)
	waitFor(t, "history after the restart", func() bool { return len(after.hs.messages(resp.DMRoomID)) == 3 })
	waitFor(t, "the pending history mark to clear", func() bool { return !after.historyPending(t, resp.DMRoomID) })
}

// Mail that arrives while New Chat is creating the room goes out after the
// room's history, which keeps everything older than it.
func TestMailDuringCreationFollowsHistory(t *testing.T) {
	ctx := context.Background()
	tb := newTestBridge(t, nil, nil)
	selfNotes(tb.mail.fakeMail, 6)
	live := tb.mail.emails["N005"]
	delete(tb.mail.emails, "N005")
	tb.hs.onCreateRoom = func() {
		tb.hs.onCreateRoom = nil
		tb.mail.addEmail(live)
		if err := tb.c.handleCreated(tb.br.Log.WithContext(ctx), []string{"N005"}); err != nil {
			t.Error(err)
		}
	}
	resp := <-createDM(tb, "me@example.org")
	room := resp.DMRoomID
	waitFor(t, "the pending history mark to clear", func() bool { return !tb.historyPending(t, room) })
	waitFor(t, "every note in the room", func() bool { return len(tb.hs.messages(room)) >= 6 })
	time.Sleep(50 * time.Millisecond)
	got := tb.hs.messages(room)
	if len(got) != 6 {
		t.Fatalf("%d messages, want 6", len(got))
	}
	for i, m := range got {
		if body := m.Content.AsMessage().Body; !strings.HasSuffix(body, fmt.Sprintf("note %d", i)) {
			t.Errorf("message %d is %q, want note %d", i, body, i)
		}
	}
}

// Mail from many of the user's own addresses (reply aliases at a wildcard
// identity's domain, such as grayson+shop=example.com@...) is the user's,
// sent through the user's one sender, not a new ghost per address. Found
// live 2026-12-06: the note-to-self backfill registered, named and seated
// a ghost for each of 16 aliases, about 0.2 s apiece.
func TestOwnAliasesNeedNoGhosts(t *testing.T) {
	ctx := context.Background()
	tb := newTestBridge(t, nil, nil)
	tb.mail.identities = append(tb.mail.identities, jmap.Identity{ID: "I3", Name: "Catch-all", Email: "*@wild.example"})
	if err := tb.c.refreshAccount(ctx); err != nil {
		t.Fatal(err)
	}
	var aliases []string
	for i := 0; i < 4; i++ {
		alias := fmt.Sprintf("box+shop%d=example.com@wild.example", i)
		aliases = append(aliases, alias)
		e := mkEmail(fmt.Sprintf("A%d", i), fmt.Sprintf("TA%d", i), alias, []string{"box@wild.example"}, nil)
		e.ReceivedAt = t0.Add(time.Duration(i) * time.Hour)
		tb.mail.addEmail(e)
	}
	resp := <-createDM(tb, "box@wild.example")
	waitFor(t, "history to fill the room", func() bool { return len(tb.hs.messages(resp.DMRoomID)) == 4 })
	for _, alias := range aliases {
		if g, err := tb.br.DB.Ghost.GetByID(ctx, makeUserID(alias)); err != nil || g != nil {
			t.Errorf("ghost made for the user's own alias %s (%v)", alias, err)
		}
	}
	if n := tb.logs.count("Updating ghost info in IfNecessary call"); n > 1 {
		t.Errorf("ghost info updated %d times for 4 messages from the user", n)
	}
}

// A room created by a remote event with no handler of its own after it
// (the group resync live mail queues for a new group) gets its room state
// at creation too.
func TestRoomStateAtEveryCreation(t *testing.T) {
	tb := newTestBridge(t, nil, nil)
	people := []string{"addr:bob@example.net", "addr:carol@example.net"}
	key := tb.c.portalKey(groupPortalID(people))
	if err := tb.c.store.putGroup(context.Background(), key.ID, people); err != nil {
		t.Fatal(err)
	}
	tb.c.queue(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventChatResync, PortalKey: key, CreatePortal: true},
		ChatInfo:  tb.c.groupChatInfo(people),
	})
	var room id.RoomID
	waitFor(t, "the group room", func() bool {
		p, _ := tb.br.DB.Portal.GetByKey(context.Background(), key)
		if p != nil {
			room = p.MXID
		}
		return room != ""
	})
	waitFor(t, "the group room's capabilities", func() bool { return tb.stateEvents(room, capabilitiesStateType) == 1 })
}
