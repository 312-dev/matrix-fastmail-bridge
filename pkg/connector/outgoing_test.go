package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

type fakeOutbox struct {
	roomNames map[string]string
	mu        sync.Mutex
	reactions map[id.EventID]id.EventID // reaction -> target
	keys      map[id.EventID]string     // reaction -> its key
	redacted  []id.EventID
	statuses  map[id.EventID]string // event -> "ok", "FAIL_PERMANENT Cancelled" or the error
	notices   []*event.MessageEventContent
	files     map[id.ContentURIString][]byte
	states    []string
	stateLog  []string // "room type content"
	pins      []string
	n         int
	// content says which rooms hold a non-state event; failing rooms error.
	content map[id.RoomID]bool
	failing map[id.RoomID]bool
	deleted []string
}

func newFakeOutbox() *fakeOutbox {
	return &fakeOutbox{reactions: map[id.EventID]id.EventID{}, keys: map[id.EventID]string{}, statuses: map[id.EventID]string{}, files: map[id.ContentURIString][]byte{}}
}

func (f *fakeOutbox) react(ctx context.Context, roomID id.RoomID, target id.EventID, key string) id.EventID {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	r := id.EventID(fmt.Sprintf("$react%d", f.n))
	f.reactions[r] = target
	f.keys[r] = key
	return r
}

func (f *fakeOutbox) unreact(ctx context.Context, roomID id.RoomID, reaction id.EventID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if reaction != "" {
		f.redacted = append(f.redacted, reaction)
	}
	delete(f.reactions, reaction)
	delete(f.keys, reaction)
}

func (f *fakeOutbox) notice(ctx context.Context, roomID id.RoomID, content *event.MessageEventContent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, content)
	return nil
}

// reactionsOn lists the bot's reaction keys on an event, sorted.
func (f *fakeOutbox) reactionsOn(target id.EventID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for r, t := range f.reactions {
		if t == target {
			keys = append(keys, f.keys[r])
		}
	}
	sort.Strings(keys)
	return keys
}

// statesOf lists the contents of one state event type sent to a room.
func (f *fakeOutbox) statesOf(roomID id.RoomID, evtType string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	prefix := string(roomID) + " " + evtType + " "
	for _, s := range f.stateLog {
		if strings.HasPrefix(s, prefix) {
			out = append(out, strings.TrimPrefix(s, prefix))
		}
	}
	return out
}

func (f *fakeOutbox) status(ctx context.Context, roomID id.RoomID, row *database.Message, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ms bridgev2.MessageStatus
	if errors.As(err, &ms) {
		f.statuses[row.MXID] = string(ms.Status) + " " + ms.Message
	} else if err != nil {
		f.statuses[row.MXID] = err.Error()
	} else {
		f.statuses[row.MXID] = "ok"
	}
}

func (f *fakeOutbox) roomHasContent(ctx context.Context, roomID id.RoomID) (bool, error) {
	if f.failing[roomID] {
		return false, fmt.Errorf("homeserver unreachable")
	}
	return f.content[roomID], nil
}

func (f *fakeOutbox) deletePortals(ctx context.Context, portals []*database.Portal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range portals {
		f.deleted = append(f.deleted, string(p.MXID))
	}
}

func (f *fakeOutbox) redact(ctx context.Context, roomID id.RoomID, evt id.EventID, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redacted = append(f.redacted, evt)
}

func (f *fakeOutbox) leave(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) {}

func (f *fakeOutbox) roomName(ctx context.Context, roomID id.RoomID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.roomNames[string(roomID)], nil
}

func (f *fakeOutbox) download(ctx context.Context, uri id.ContentURIString, file *event.EncryptedFileInfo) ([]byte, error) {
	return f.files[uri], nil
}

func (f *fakeOutbox) state(ctx context.Context, roomID id.RoomID, evtType event.Type, content json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states = append(f.states, string(content))
	f.stateLog = append(f.stateLog, string(roomID)+" "+evtType.Type+" "+string(content))
	return nil
}

func (f *fakeOutbox) pin(ctx context.Context, room networkid.PortalKey, target id.EventID, pinned bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pins = append(f.pins, fmt.Sprintf("%s=%v", target, pinned))
	return nil
}

func (f *fakeOutbox) get(evt id.EventID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses[evt]
}

func (f *fakeOutbox) pendingReactions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reactions)
}

// outgoingFixture is a client with a real bridgev2 message table, a person
// room with Bob, and the Matrix side faked.
func outgoingFixture(t *testing.T) (*EmailClient, *fakeMail, *fakeOutbox, *bridgev2.Portal) {
	t.Helper()
	c, fm := newTestClient(t)
	ctx := context.Background()
	raw, err := dbutil.NewWithDialect(":memory:", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	raw.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	db := database.New("fastmail", c.Main.GetDBMetaTypes(), raw)
	if err = db.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	c.Main.Bridge = &bridgev2.Bridge{ID: "fastmail", DB: db}
	out := newFakeOutbox()
	c.out = out
	// The test bridge has a database but no ghost machinery.
	c.syncGhostFunc = func(context.Context, *person) {}
	c.existingPortalFunc = func(_ context.Context, row *database.Portal) *bridgev2.Portal {
		return &bridgev2.Portal{Portal: row}
	}
	portalID := startChat(t, c, "bob@example.net")
	portal := testPortal(portalID, &PortalMetadata{Kind: portalKindPerson})
	if err = db.Portal.Insert(ctx, portal.Portal); err != nil {
		t.Fatal(err)
	}
	return c, fm, out, portal
}

var evtCounter int

func matrixMsg(portal *bridgev2.Portal, text string) *bridgev2.MatrixMessage {
	evtCounter++
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text}
	return &bridgev2.MatrixMessage{MatrixEventBase: bridgev2.MatrixEventBase[*event.MessageEventContent]{
		Event: &event.Event{
			ID: id.EventID("$e" + strings.Repeat("x", evtCounter)), Sender: "@me:example.org", RoomID: portal.MXID,
			Timestamp: t0.UnixMilli(), Type: event.EventMessage, Content: event.Content{Parsed: content, Raw: map[string]any{}},
		},
		Content: content,
		Portal:  portal,
	}}
}

// saveIncoming stores an email in the room the way an incoming message is.
func saveIncoming(t *testing.T, c *EmailClient, portal *bridgev2.Portal, e *jmap.Email) {
	t.Helper()
	err := c.Main.Bridge.DB.Message.Insert(context.Background(), &database.Message{
		ID: makeMessageID(e.ID), MXID: id.EventID("$in" + e.ID), Room: portal.PortalKey,
		SenderID: makeUserID(firstAddress(e.From)), Timestamp: e.ReceivedAt,
		Metadata: emailMetadata(e, c.isMine(firstAddress(e.From)), ""),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Ruling 5a: lines typed within the window become one email; the bot's
// reactions go and every message gets its delivery status only when it is
// sent.
func TestCooldownGroupsMessages(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	c.pending.delay = func() time.Duration { return 80 * time.Millisecond }
	m1, m2 := matrixMsg(portal, "Running late"), matrixMsg(portal, "be there at 7")
	for _, m := range []*bridgev2.MatrixMessage{m1, m2} {
		resp, err := c.HandleMatrixMessage(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Pending || !isPendingMessageID(resp.DB.ID) {
			t.Fatalf("not held: %+v", resp)
		}
	}
	if out.pendingReactions() != 3 || out.get(m1.Event.ID) != "" {
		t.Fatalf("while waiting: reactions %d status %q", out.pendingReactions(), out.get(m1.Event.ID))
	}
	waitFor(t, "send", func() bool { return out.get(m2.Event.ID) != "" })
	if len(fm.sent) != 1 {
		t.Fatalf("sent %d emails", len(fm.sent))
	}
	d := fm.sent[0]
	if d.TextBody != "Running late\nbe there at 7" || len(d.To) != 1 || d.To[0].Email != "bob@example.net" || d.From.Email != "me@example.org" {
		t.Errorf("draft %+v", d)
	}
	if out.get(m1.Event.ID) != "ok" || out.pendingReactions() != 0 {
		t.Errorf("after send: status %q reactions %d", out.get(m1.Event.ID), out.pendingReactions())
	}
	row, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m1.Event.ID)
	if row == nil || row.ID != makeMessageID("S1") || row.Metadata.(*MessageMetadata).Pending != nil {
		t.Errorf("row after send %+v", row)
	}
	row2, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m2.Event.ID)
	if row2 == nil || row2.ID != row.ID || row2.PartID != matrixPartID(string(m2.Event.ID)) {
		t.Errorf("second row %+v", row2)
	}
}

// Edits and deletes before the timer fires change the email.
func TestEditAndDeleteWhilePending(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	c.pending.delay = func() time.Duration { return 80 * time.Millisecond }
	m1, m2 := matrixMsg(portal, "helo"), matrixMsg(portal, "oops")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	_, _ = c.HandleMatrixMessage(ctx, m2)
	target, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m1.Event.ID)
	err := c.HandleMatrixEdit(ctx, &bridgev2.MatrixEdit{
		MatrixEventBase: bridgev2.MatrixEventBase[*event.MessageEventContent]{Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "hello"}, Portal: portal, Event: &event.Event{ID: "$edit"}},
		EditTarget:      target,
	})
	if err != nil {
		t.Fatal(err)
	}
	t2, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m2.Event.ID)
	if err = c.HandleMatrixMessageRemove(ctx, &bridgev2.MatrixMessageRemove{
		MatrixEventBase: bridgev2.MatrixEventBase[*event.RedactionEventContent]{Portal: portal, Event: &event.Event{ID: "$redact"}},
		TargetMessage:   t2,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "send", func() bool { return out.get(m1.Event.ID) != "" })
	if len(fm.sent) != 1 || fm.sent[0].TextBody != "hello" {
		t.Errorf("sent %+v", fm.sent)
	}
}

func TestCancelCommandDropsPending(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	m1 := matrixMsg(portal, "never mind")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	if n := c.pending.cancel(ctx, portal.PortalKey); n != 1 {
		t.Fatalf("cancelled %d", n)
	}
	time.Sleep(20 * time.Millisecond)
	if len(fm.sent) != 0 || out.pendingReactions() != 0 || !strings.Contains(out.get(m1.Event.ID), "ancel") {
		t.Errorf("sent %d reactions %d status %q", len(fm.sent), out.pendingReactions(), out.get(m1.Event.ID))
	}
	if row, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m1.Event.ID); row != nil {
		t.Error("cancelled row kept")
	}
}

func TestSendNow(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	m1 := matrixMsg(portal, "now please")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	if !c.pending.sendNow(ctx, portal.PortalKey) {
		t.Fatal("nothing to send")
	}
	if len(fm.sent) != 1 || out.get(m1.Event.ID) != "ok" {
		t.Errorf("sent %d status %q", len(fm.sent), out.get(m1.Event.ID))
	}
}

func TestNoDelaySendsAtOnce(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	resp, err := c.HandleMatrixMessage(ctx, matrixMsg(portal, "quick"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Pending || resp.DB.ID != makeMessageID("S1") || len(fm.sent) != 1 {
		t.Errorf("resp %+v sent %d", resp, len(fm.sent))
	}
}

// Ruling 5: a plain message continues the latest thread with the person.
func TestContinuesLatestThread(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	old := mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	old.Subject = "Dinner"
	old.ReceivedAt = t0.Add(-2 * time.Hour)
	latest := mkEmail("E2", "T2", "bob@work.example.net", []string{"alias@example.org"}, nil)
	latest.Subject = "Re: Boat trip"
	latest.References = []string{"root@example.net"}
	latest.ReceivedAt = t0.Add(-time.Hour)
	saveIncoming(t, c, portal, old)
	saveIncoming(t, c, portal, latest)
	_, err := c.HandleMatrixMessage(ctx, matrixMsg(portal, "sounds good"))
	if err != nil {
		t.Fatal(err)
	}
	d := fm.sent[0]
	if d.Subject != "Re: Boat trip" || d.InReplyTo[0] != "E2@example.com" || strings.Join(d.References, " ") != "root@example.net E2@example.com" {
		t.Errorf("threading %+v", d)
	}
	if d.To[0].Email != "bob@work.example.net" {
		t.Errorf("to %v", d.To)
	}
	// Ruling 6: they last wrote to the alias, so it answers from the alias.
	if d.From.Email != "alias@example.org" || d.IdentityID != "I2" {
		t.Errorf("from %v identity %s", d.From, d.IdentityID)
	}
}

// A Matrix reply answers that email, to the address it came from.
// A reply to an email's attached original (sent before its text, without
// email metadata) still answers that email.
func TestReplyToEmailWhoseFirstPartIsTheOriginal(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	e := mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	e.Subject = "Dinner"
	err := c.Main.Bridge.DB.Message.Insert(ctx, &database.Message{
		ID: makeMessageID(e.ID), PartID: partOriginal, MXID: "$origE1", Room: portal.PortalKey,
		SenderID: makeUserID("bob@example.net"), Timestamp: e.ReceivedAt, Metadata: &MessageMetadata{},
	})
	if err != nil {
		t.Fatal(err)
	}
	saveIncoming(t, c, portal, e)
	m := matrixMsg(portal, "yes to dinner")
	m.ReplyTo, _ = c.Main.Bridge.DB.Message.GetPartByMXID(ctx, "$origE1")
	if _, err := c.HandleMatrixMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	if d := fm.sent[0]; d.Subject != "Re: Dinner" || len(d.InReplyTo) == 0 || d.InReplyTo[0] != "E1@example.com" {
		t.Errorf("reply %+v", d)
	}
}

func TestReplyAnswersThatEmail(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	old := mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	old.Subject = "Dinner"
	old.ReceivedAt = t0.Add(-2 * time.Hour)
	latest := mkEmail("E2", "T2", "bob@example.net", []string{"me@example.org"}, nil)
	latest.ReceivedAt = t0.Add(-time.Hour)
	saveIncoming(t, c, portal, old)
	saveIncoming(t, c, portal, latest)
	m := matrixMsg(portal, "yes to dinner")
	m.ReplyTo, _ = c.Main.Bridge.DB.Message.GetPartByMXID(ctx, "$inE1")
	if _, err := c.HandleMatrixMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	if d := fm.sent[0]; d.Subject != "Re: Dinner" || d.InReplyTo[0] != "E1@example.com" {
		t.Errorf("reply %+v", d)
	}
}

// Ruling 8: a subject starts a new thread; with no thread at all the
// subject is empty.
func TestSubjectStartsNewThread(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "first ever"))
	if d := fm.sent[0]; d.Subject != "" || len(d.InReplyTo) != 0 {
		t.Errorf("no thread: %+v", d)
	}
	saveIncoming(t, c, portal, mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil))
	m := matrixMsg(portal, "new topic")
	m.Event.Content.Raw[subjectKey] = "Garden party"
	_, _ = c.HandleMatrixMessage(ctx, m)
	if d := fm.sent[1]; d.Subject != "Garden party" || len(d.InReplyTo) != 0 {
		t.Errorf("subject key: %+v", d)
	}
	portal.Metadata.(*PortalMetadata).NextSubject = "From the command"
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "another"))
	if d := fm.sent[2]; d.Subject != "From the command" || portal.Metadata.(*PortalMetadata).NextSubject != "" {
		t.Errorf("subject command: %+v", d)
	}
}

// Ruling 9: a group room answers everyone on the latest email.
func TestGroupReplyAll(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	startChat(t, c, "carol@example.net")
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	gid := groupPortalID(people)
	_ = c.store.putGroup(ctx, gid, people)
	portal := testPortal(gid, &PortalMetadata{Kind: portalKindGroup, People: people})
	_ = c.Main.Bridge.DB.Portal.Insert(ctx, portal.Portal)
	e := mkEmail("E1", "T1", "carol@example.net", []string{"me@example.org", "bob@example.net"}, []string{"dave@example.net"})
	saveIncoming(t, c, portal, e)
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "count me in"))
	d := fm.sent[0]
	var to, cc []string
	for _, a := range d.To {
		to = append(to, a.Email)
	}
	for _, a := range d.CC {
		cc = append(cc, a.Email)
	}
	if strings.Join(to, ",") != "carol@example.net,bob@example.net" || strings.Join(cc, ",") != "dave@example.net" {
		t.Errorf("to %v cc %v", to, cc)
	}
}

func TestSendFromRule(t *testing.T) {
	c, _ := newTestClient(t)
	pm := &PortalMetadata{}
	if id, from := c.sendingIdentity(pm); id.ID != "I1" || from != "me@example.org" {
		t.Errorf("default: %s %s", id.ID, from)
	}
	pm.Addressed = "alias@example.org"
	if id, _ := c.sendingIdentity(pm); id.ID != "I2" {
		t.Errorf("addressed: %s", id.ID)
	}
	pm.Chosen = "me@example.org"
	if id, _ := c.sendingIdentity(pm); id.ID != "I1" {
		t.Errorf("chosen: %s", id.ID)
	}
}

// Ruling 21: a sent email cannot be edited; with send_corrections the new
// text goes out as a correction.
func TestEditAfterSend(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	m := matrixMsg(portal, "see you at 6")
	resp, _ := c.HandleMatrixMessage(ctx, m)
	resp.DB.MXID = m.Event.ID
	_ = c.Main.Bridge.DB.Message.Insert(ctx, resp.DB)
	edit := &bridgev2.MatrixEdit{
		MatrixEventBase: bridgev2.MatrixEventBase[*event.MessageEventContent]{Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "see you at 7"}, Portal: portal, Event: &event.Event{ID: "$edit"}},
		EditTarget:      resp.DB,
	}
	if err := c.HandleMatrixEdit(ctx, edit); err == nil {
		t.Error("edit after send accepted")
	}
	c.Main.Config.SendCorrections = true
	if err := c.HandleMatrixEdit(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if len(fm.sent) != 2 || fm.sent[1].TextBody != "Correction: see you at 7" || fm.sent[1].InReplyTo[0] != fm.sent[0].MessageID {
		t.Errorf("correction %+v", fm.sent[len(fm.sent)-1])
	}
}

// Ruling 20: reactions stay on the Matrix side.
func TestReactionsIgnored(t *testing.T) {
	c, fm, _, portal := outgoingFixture(t)
	r := &bridgev2.MatrixReaction{MatrixEventBase: bridgev2.MatrixEventBase[*event.ReactionEventContent]{
		Portal: portal, Content: &event.ReactionEventContent{RelatesTo: event.RelatesTo{Key: "👍"}},
	}}
	if _, err := c.PreHandleMatrixReaction(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HandleMatrixReaction(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if len(fm.sent) != 0 || len(fm.updates) != 0 {
		t.Error("reaction reached Fastmail")
	}
}

func TestAttachmentSent(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	out.files["mxc://example.org/photo"] = []byte("JPEGDATA")
	m := matrixMsg(portal, "beach.jpg")
	m.Content.MsgType = event.MsgImage
	m.Content.URL = "mxc://example.org/photo"
	m.Content.Info = &event.FileInfo{MimeType: "image/jpeg"}
	if _, err := c.HandleMatrixMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	d := fm.sent[0]
	if len(d.Attachments) != 1 || d.Attachments[0].Name != "beach.jpg" || d.Attachments[0].Type != "image/jpeg" || string(fm.blobs[d.Attachments[0].BlobID]) != "JPEGDATA" {
		t.Errorf("attachments %+v", d.Attachments)
	}
	if strings.Contains(d.TextBody, "beach.jpg") {
		t.Errorf("file name used as the body: %q", d.TextBody)
	}
}
