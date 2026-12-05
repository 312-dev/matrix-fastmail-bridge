package connector

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

type eventLog struct{ events []bridgev2.RemoteEvent }

func capture(c *EmailClient) *eventLog {
	l := &eventLog{}
	c.queue = func(evt bridgev2.RemoteEvent) { l.events = append(l.events, evt) }
	c.saveLogin = func(ctx context.Context) {}
	return l
}

func (l *eventLog) types() []bridgev2.RemoteEventType {
	var out []bridgev2.RemoteEventType
	for _, e := range l.events {
		out = append(out, e.GetType())
	}
	return out
}

// Ruling 4: the first connection starts from the current state without
// importing anything; history comes from backfill when a chat is created.
func TestFirstConnectStartsAtCurrentState(t *testing.T) {
	c, fm := newTestClient(t)
	l := capture(c)
	fm.emailState = "e7"
	fm.addEmail(mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil))
	if err := c.syncChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.meta().EmailState != "e7" || len(l.events) != 0 {
		t.Errorf("state %q events %v", c.meta().EmailState, l.types())
	}
}

func TestChangesBridgeNewMail(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	l := capture(c)
	startChat(t, c, "bob@example.net")
	startChat(t, c, "carol@example.net")
	c.meta().EmailState = "e1"
	fm.emailState = "e3"
	fm.addEmail(mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil))
	fm.addEmail(mkEmail("M2", "T2", "stranger@example.net", []string{"me@example.org"}, nil))
	fm.addEmail(mkEmail("M3", "T3", "carol@example.net", []string{"me@example.org", "bob@example.net"}, nil))
	fm.changes["e1"] = &jmap.Changes{OldState: "e1", NewState: "e2", HasMoreChanges: true, Created: []string{"M1", "M2"}}
	fm.changes["e2"] = &jmap.Changes{OldState: "e2", NewState: "e3", Created: []string{"M3"}}
	if err := c.syncChanges(ctx); err != nil {
		t.Fatal(err)
	}
	if c.meta().EmailState != "e3" {
		t.Errorf("state %q", c.meta().EmailState)
	}
	got := l.types()
	want := []bridgev2.RemoteEventType{bridgev2.RemoteEventMessage, bridgev2.RemoteEventChatResync, bridgev2.RemoteEventMessage}
	if len(got) != len(want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d: %v want %v", i, got[i], want[i])
		}
	}
	msg := l.events[0].(*simplevent.Message[*jmap.Email])
	if msg.ID != "M1" || msg.PortalKey.ID != "mailto:bob@example.net" || msg.Sender.Sender != "mailto:bob@example.net" {
		t.Errorf("message %+v", msg.EventMeta)
	}
	resync := l.events[1].(*simplevent.ChatResync)
	if !resync.CreatePortal || len(resync.ChatInfo.Members.MemberMap) != 3 {
		t.Errorf("group creation %+v", resync)
	}
}

func TestChangesFallBackWhenStateTooOld(t *testing.T) {
	c, fm := newTestClient(t)
	l := capture(c)
	startChat(t, c, "bob@example.net")
	c.meta().EmailState = "ancient"
	c.meta().LastSync = t0.Add(-time.Hour).UnixMilli()
	fm.emailState = "e9"
	old := mkEmail("M0", "T0", "bob@example.net", []string{"me@example.org"}, nil)
	old.ReceivedAt = t0.Add(-48 * time.Hour)
	fm.addEmail(old)
	fm.addEmail(mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil))
	if err := c.syncChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.meta().EmailState != "e9" || len(l.events) != 1 || l.events[0].(*simplevent.Message[*jmap.Email]).ID != "M1" {
		t.Errorf("catch-up: state %q events %d", c.meta().EmailState, len(l.events))
	}
}

func TestBounceIsNotAMessage(t *testing.T) {
	c, fm := newTestClient(t)
	l := capture(c)
	startChat(t, c, "bob@example.net")
	c.meta().EmailState = "e1"
	fm.emailState = "e2"
	sent := mkEmail("S1", "T1", "me@example.org", []string{"bob@example.net"}, nil)
	sent.MessageID = []string{"sent1@example.org"}
	fm.addEmail(sent)
	bounce := mkEmail("B1", "T9", "MAILER-DAEMON@example.net", []string{"me@example.org"}, nil)
	bounce.BodyStructure = &jmap.BodyPart{Type: "multipart/report", SubParts: []jmap.BodyPart{
		{Type: "text/plain", BlobID: "Btext"},
		{Type: "message/delivery-status", BlobID: "Bstatus"},
		{Type: "text/rfc822-headers", BlobID: "Bheaders"},
	}}
	fm.blobs["Bheaders"] = []byte("Message-ID: <sent1@example.org>\r\nTo: bob@example.net\r\n\r\n")
	fm.addEmail(bounce)
	fm.changes["e1"] = &jmap.Changes{NewState: "e2", Created: []string{"B1"}}
	var bounced []string
	c.markBounced = func(ctx context.Context, emailID, reason string) { bounced = append(bounced, emailID) }
	if err := c.syncChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(l.events) != 0 || len(bounced) != 1 || bounced[0] != "S1" {
		t.Errorf("events %v bounced %v", l.types(), bounced)
	}
}

func TestFirstInThread(t *testing.T) {
	c, fm := newTestClient(t)
	a := mkEmail("A", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	b := mkEmail("B", "T1", "me@example.org", []string{"bob@example.net"}, nil)
	b.ReceivedAt = t0.Add(time.Hour)
	fm.addEmail(a)
	fm.addEmail(b)
	firsts := c.threadFirsts(context.Background(), []*jmap.Email{a, b})
	if !firsts["A"] || firsts["B"] {
		t.Errorf("firsts %v", firsts)
	}
}

func TestObserveLiveRecordsAddresses(t *testing.T) {
	c, _ := newTestClient(t)
	portal := testPortal("mailto:bob@example.net", &PortalMetadata{Kind: portalKindPerson})
	e := mkEmail("M1", "T1", "bob@work.example.net", []string{"alias@example.org"}, nil)
	c.observeLive(context.Background(), portal, e, &route{})
	pm := portal.Metadata.(*PortalMetadata)
	if pm.TheirLast != "bob@work.example.net" || pm.Addressed != "alias@example.org" {
		t.Errorf("meta %+v", pm)
	}
}
