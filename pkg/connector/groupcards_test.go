package connector

import (
	"context"
	"testing"

	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// paytonGroupFixture is the live case of 2026-12-06: a group room with Bob,
// Carol and Payton, made while payton@example.net belonged to the "Pea"
// card (the lowest id), so the room's people key names that card and its
// generated name says "Pea". Payton's own card, D-Wew, then becomes a VIP
// and owns the address.
func paytonGroupFixture(t *testing.T) (*EmailClient, *fakeMail, *fakeOutbox, *eventLog, *PortalMetadata) {
	t.Helper()
	ctx := context.Background()
	c, fm, out, _ := outgoingFixture(t)
	c.Main.Bridge.BackgroundCtx = ctx
	fm.addCard(&jmap.Card{ID: "D-Pvb", UID: "uid-pea", Name: &jmap.CardName{Full: "Pea"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-Wew", UID: "uid-payton", Name: &jmap.CardName{Full: "Payton Adams"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	if err := c.loadCards(ctx); err != nil {
		t.Fatal(err)
	}
	l := capture(c)
	first := mkEmail("P1", "TP1", "bob@example.net", []string{"me@example.org", "carol@example.net", "payton@example.net"}, nil)
	fm.addEmail(first)
	r, err := c.routeEmail(ctx, first)
	if err != nil || r == nil || !r.newPortal {
		t.Fatalf("first email route %+v %v", r, err)
	}
	if err = c.recordRoute(ctx, first, r); err != nil {
		t.Fatal(err)
	}
	info := c.groupChatInfo(r.people)
	if *info.Name != "Pea, bob@example.net and carol@example.net" {
		t.Fatalf("name before %q", *info.Name)
	}
	meta := &PortalMetadata{Kind: portalKindGroup, People: r.people, NameMarked: true}
	group := testPortal(r.portalID, meta)
	group.MXID = "!payton-group:example.org"
	group.Name, group.NameSet = *info.Name, true
	if err = c.Main.Bridge.DB.Portal.Insert(ctx, group.Portal); err != nil {
		t.Fatal(err)
	}
	out.roomNames = map[string]string{string(group.MXID): group.Name}

	addVIPs(fm, "uid-payton")
	fm.cardChgs["c0"] = &jmap.Changes{OldState: "c0", NewState: "c1", Created: []string{"D-1", "D-2"}}
	fm.cardState = "c1"
	c.meta().CardState = "c0"
	l.events = nil
	return c, fm, out, l, meta
}

func groupResyncFor(l *eventLog, portalID string) *simplevent.ChatResync {
	for _, e := range l.events {
		if r, ok := e.(*simplevent.ChatResync); ok && string(r.PortalKey.ID) == portalID {
			return r
		}
	}
	return nil
}

// New mail with the same people, in a new thread, goes to the existing
// group room after the card-owner change, not to a new one.
func TestCardOwnerChangeKeepsGroupRoom(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _, _ := paytonGroupFixture(t)
	before, _ := c.store.portalForThread(ctx, "TP1")
	if err := c.syncCards(ctx); err != nil {
		t.Fatal(err)
	}
	next := mkEmail("P2", "TP2", "carol@example.net", []string{"me@example.org", "bob@example.net", "payton@example.net"}, nil)
	fm.addEmail(next)
	r, err := c.routeEmail(ctx, next)
	if err != nil || r == nil {
		t.Fatalf("route %+v %v", r, err)
	}
	if r.newPortal || r.portalID != before {
		t.Errorf("new thread routed to %s (new %v), want the existing room %s", r.portalID, r.newPortal, before)
	}
}

// A group room's generated name follows its members' names: the contact
// sync that gives Payton's address to "Payton Adams" renames the room.
func TestCardOwnerChangeRenamesGeneratedGroupName(t *testing.T) {
	ctx := context.Background()
	c, _, _, l, _ := paytonGroupFixture(t)
	portalID, _ := c.store.portalForThread(ctx, "TP1")
	if err := c.syncCards(ctx); err != nil {
		t.Fatal(err)
	}
	r := groupResyncFor(l, string(portalID))
	if r == nil || r.ChatInfo == nil || r.ChatInfo.Name == nil || *r.ChatInfo.Name != "Payton, bob@example.net and carol@example.net" {
		t.Fatalf("resync %+v, want the name Payton, bob@example.net and carol@example.net", r)
	}
}

// A name set by hand is never replaced: the room still moves to the new
// people, but its resync carries no name.
func TestCardOwnerChangeKeepsHandSetName(t *testing.T) {
	ctx := context.Background()
	c, _, out, l, _ := paytonGroupFixture(t)
	portalID, _ := c.store.portalForThread(ctx, "TP1")
	out.roomNames["!payton-group:example.org"] = "Book club"
	if err := c.syncCards(ctx); err != nil {
		t.Fatal(err)
	}
	r := groupResyncFor(l, string(portalID))
	if r == nil || r.ChatInfo == nil {
		t.Fatal("no resync for the moved group")
	}
	if r.ChatInfo.Name != nil {
		t.Errorf("hand-set name replaced with %q", *r.ChatInfo.Name)
	}
}

// The resync at connect renames a generated name too (here the card owner
// changed while the bridge was down).
func TestConnectRenamesGeneratedGroupName(t *testing.T) {
	ctx := context.Background()
	c, _, _, l, _ := paytonGroupFixture(t)
	portalID, _ := c.store.portalForThread(ctx, "TP1")
	if err := c.loadCards(ctx); err != nil {
		t.Fatal(err)
	}
	c.resyncGroups(ctx)
	r := groupResyncFor(l, string(portalID))
	if r == nil || r.ChatInfo.Name == nil || *r.ChatInfo.Name != "Payton, bob@example.net and carol@example.net" {
		t.Fatalf("resync %+v", r)
	}
	// Nothing left to change: a second pass queues nothing.
	row, _ := c.Main.Bridge.DB.Portal.GetByKey(ctx, c.portalKey(portalID))
	row.Name = *r.ChatInfo.Name
	_ = c.Main.Bridge.DB.Portal.Update(ctx, row)
	l.events = nil
	c.resyncGroups(ctx)
	if len(l.events) != 0 {
		t.Errorf("second pass queued %d events", len(l.events))
	}
}

// Someone newly CC'd into a room with a hand-set name joins without the
// name being rebuilt.
func TestNewlyCCdKeepsHandSetName(t *testing.T) {
	ctx := context.Background()
	c, fm, out, l, _ := paytonGroupFixture(t)
	portalID, _ := c.store.portalForThread(ctx, "TP1")
	out.roomNames["!payton-group:example.org"] = "Book club"
	more := mkEmail("P3", "TP1", "bob@example.net", []string{"me@example.org", "carol@example.net", "payton@example.net"}, []string{"dave@example.net"})
	fm.addEmail(more)
	r, err := c.routeEmail(ctx, more)
	if err != nil || r == nil || r.portalID != portalID || len(r.joined) != 1 {
		t.Fatalf("route %+v %v", r, err)
	}
	c.queueEmail(ctx, more, r, convertOpts{joined: r.joined}, false)
	rs := groupResyncFor(l, string(portalID))
	if rs == nil {
		t.Fatal("no resync for the newly CC'd person")
	}
	if rs.ChatInfo.Name != nil {
		t.Errorf("hand-set name replaced with %q", *rs.ChatInfo.Name)
	}
}
