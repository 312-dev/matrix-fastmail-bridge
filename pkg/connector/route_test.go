package connector

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

func addr(list ...string) []jmap.EmailAddress {
	var out []jmap.EmailAddress
	for _, a := range list {
		out = append(out, jmap.EmailAddress{Email: a})
	}
	return out
}

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func mkEmail(id, thread, from string, to, cc []string) *jmap.Email {
	return &jmap.Email{
		ID: id, ThreadID: thread, ReceivedAt: t0, MailboxIDs: map[string]bool{"inbox": true},
		From: addr(from), To: addr(to...), CC: addr(cc...), Subject: "Hello",
		MessageID: []string{id + "@example.com"},
	}
}

// startChat adds a person the way create_dm does.
func startChat(t *testing.T, c *EmailClient, identifier string) networkid.PortalID {
	t.Helper()
	p, err := c.resolvePerson(identifier)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := c.preparePersonPortal(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRouteOneToOne(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(ctx)
	alice := startChat(t, c, "alice@example.com")

	// From any address on her card, to any of mine.
	r, _ := c.routeEmail(ctx, mkEmail("M1", "T1", "alice@work.example.org", []string{"alias@example.org"}, nil))
	if r == nil || r.portalID != alice || r.replyOnlySender {
		t.Fatalf("route %+v", r)
	}
	// My sent mail to her.
	r, _ = c.routeEmail(ctx, mkEmail("M2", "T1", "me@example.org", []string{"Alice@Example.com"}, nil))
	if r == nil || r.portalID != alice || !r.fromMe {
		t.Errorf("sent mail route %+v", r)
	}
	// Someone never started: stays in Fastmail.
	if r, _ = c.routeEmail(ctx, mkEmail("M3", "T3", "stranger@example.net", []string{"me@example.org"}, nil)); r != nil {
		t.Errorf("unstarted person bridged: %+v", r)
	}
	// Note to self.
	if r, _ = c.routeEmail(ctx, mkEmail("M4", "T4", "me@example.org", []string{"alias@example.org"}, nil)); r != nil {
		t.Errorf("note to self bridged: %+v", r)
	}
}

func TestRouteBCC(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	bob := startChat(t, c, "bob@example.net")
	e := mkEmail("M1", "T1", "bob@example.net", []string{"carol@example.net", "dave@example.net"}, nil)
	r, _ := c.routeEmail(ctx, e)
	if r == nil || r.portalID != bob || !r.replyOnlySender {
		t.Errorf("BCC'd mail goes to the sender's chat, replies to the sender only: %+v", r)
	}
}

func TestRouteGroup(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(ctx)
	startChat(t, c, "alice@example.com")

	e := mkEmail("M1", "T1", "alice@work.example.org", []string{"me@example.org", "bob@example.net"}, []string{"carol@example.net"})
	r, _ := c.routeEmail(ctx, e)
	if r == nil || r.kind != portalKindGroup || !r.newPortal || len(r.people) != 3 {
		t.Fatalf("group route %+v", r)
	}
	if r.portalID != groupPortalID([]string{"card:C1", "mailto:bob@example.net", "mailto:carol@example.net"}) {
		t.Errorf("group id %q", r.portalID)
	}
	if err := c.recordRoute(ctx, e, r); err != nil {
		t.Fatal(err)
	}
	// Same set of people, new thread: same room.
	r2, _ := c.routeEmail(ctx, mkEmail("M2", "T2", "bob@example.net", []string{"alice@example.com", "carol@example.net", "me@example.org"}, nil))
	if r2 == nil || r2.portalID != r.portalID || r2.newPortal {
		t.Errorf("second thread %+v", r2)
	}
	// Dave CC'd later in thread T1: joins the room, with a notice.
	r3, _ := c.routeEmail(ctx, mkEmail("M3", "T1", "bob@example.net", []string{"alice@example.com", "carol@example.net", "me@example.org"}, []string{"dave@example.net"}))
	if r3 == nil || r3.portalID != r.portalID || len(r3.joined) != 1 || r3.joined[0] != "mailto:dave@example.net" {
		t.Errorf("newly CC'd %+v", r3)
	}
	// Nobody added: not bridged.
	r4, _ := c.routeEmail(ctx, mkEmail("M4", "T4", "x@example.net", []string{"me@example.org", "y@example.net"}, nil))
	if r4 != nil {
		t.Errorf("group without an added person bridged: %+v", r4)
	}
}

func TestRouteGroupToggleOff(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	c.Main.Config.BridgeGroupThreads = false
	bob := startChat(t, c, "bob@example.net")
	r, _ := c.routeEmail(ctx, mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org", "carol@example.net"}, nil))
	if r == nil || r.portalID != bob || !r.replyOnlySender {
		t.Errorf("bridge_group_threads off: %+v", r)
	}
}

func TestRouteListMail(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	startChat(t, c, "bob@example.net")
	e := mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	e.ListID = "<dev.lists.example.net>"
	if r, _ := c.routeEmail(ctx, e); r != nil {
		t.Errorf("list mail bridged by default: %+v", r)
	}
	c.Main.Config.BridgeListMail = true
	if r, _ := c.routeEmail(ctx, e); r == nil {
		t.Error("bridge_list_mail on: list mail dropped")
	}
}

func TestRouteSkipsDraftsTrashSpam(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	startChat(t, c, "bob@example.net")
	for _, mb := range []string{"trash", "spam", "drafts"} {
		e := mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
		e.MailboxIDs = map[string]bool{mb: true}
		if r, _ := c.routeEmail(ctx, e); r != nil {
			t.Errorf("%s mail bridged", mb)
		}
	}
}
