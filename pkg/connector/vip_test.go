package connector

import (
	"context"
	"testing"

	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// Fastmail keeps VIPs as a group card named "VIPs" whose members are keyed
// by the member cards' uid.
func addVIPs(fm *fakeMail, uids ...string) {
	members := map[string]bool{}
	for _, u := range uids {
		members[u] = true
	}
	fm.addCard(&jmap.Card{ID: "D-1", Kind: "group", Name: &jmap.CardName{Full: "VIPs"}, Members: members})
	fm.addCard(&jmap.Card{ID: "D-2", Kind: "group", Name: &jmap.CardName{Full: "My Contacts"}, Members: map[string]bool{"uid-carol": true}})
}

func vipFixture(t *testing.T) (*EmailClient, *fakeMail, *eventLog) {
	c, fm := newTestClient(t)
	l := capture(c)
	alice := aliceCard()
	alice.UID = "uid-alice"
	fm.addCard(alice)
	fm.addCard(&jmap.Card{ID: "C2", UID: "urn:uuid:uid-bob", Name: &jmap.CardName{Full: "Bob Builder"}, Emails: map[string]jmap.CardEmail{"e": {Address: "bob@example.net"}}})
	fm.addCard(&jmap.Card{ID: "C3", UID: "uid-carol", Name: &jmap.CardName{Full: "Carol"}, Emails: map[string]jmap.CardEmail{"e": {Address: "carol@example.net"}}})
	fm.addCard(&jmap.Card{ID: "C4", UID: "uid-noemail", Name: &jmap.CardName{Full: "Phone Only"}})
	addVIPs(fm, "uid-alice", "uid-bob", "uid-noemail")
	if err := c.loadCards(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, fm, l
}

func TestVIPsFromGroupCard(t *testing.T) {
	c, _, _ := vipFixture(t)
	got := map[string]bool{}
	for _, p := range c.dir.vips("VIPs") {
		got[p.CardID] = true
	}
	if len(got) != 2 || !got["C1"] || !got["C2"] {
		t.Errorf("VIPs with an address: %v", got)
	}
	if len(c.dir.search("")) != 3 {
		t.Error("group cards must not be listed as contacts")
	}
}

func TestVIPRoomsCreatedAutomatically(t *testing.T) {
	ctx := context.Background()
	c, fm, l := vipFixture(t)
	startChat(t, c, "bob@example.net") // already started by hand
	fm.addEmail(mkEmail("M0", "T0", "alice@example.com", []string{"me@example.org"}, nil))
	if err := c.ensureVIPRooms(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.events) != 1 {
		t.Fatalf("events %v", l.types())
	}
	resync := l.events[0].(*simplevent.ChatResync)
	if !resync.CreatePortal || resync.PortalKey.ID != "card:C1" || !resync.ChatInfo.CanBackfill {
		t.Errorf("resync %+v", resync.EventMeta)
	}
	if p, _ := c.store.portalForAddress(ctx, "alice@work.example.org"); p != "card:C1" {
		t.Errorf("VIP addresses not recorded: %q", p)
	}
	// Second run: nothing new.
	l.events = nil
	_ = c.ensureVIPRooms(ctx)
	if len(l.events) != 0 {
		t.Errorf("rooms created twice: %v", l.types())
	}
	// Mail from a VIP now routes to their room.
	r, _ := c.routeEmail(ctx, mkEmail("M1", "T1", "alice@example.com", []string{"me@example.org"}, nil))
	if r == nil || r.portalID != "card:C1" {
		t.Errorf("route %+v", r)
	}
}

// A room exists only with something in it. A VIP whose mail is all group
// mail (or who has none yet) is started, so their group threads are found
// and their mail is bridged, but their own room waits for mail with them
// alone and is created by it.
func TestVIPRoomWaitsForItsOwnMail(t *testing.T) {
	ctx := context.Background()
	c, fm, l := vipFixture(t)
	fm.addEmail(mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org", "carol@example.net"}, nil))
	if err := c.ensureVIPRooms(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.events) != 0 {
		t.Fatalf("rooms created with nothing to put in them: %v", l.types())
	}
	if p, _ := c.store.portalForAddress(ctx, "bob@example.net"); p != "card:C2" {
		t.Fatalf("VIP not started: %q", p)
	}
	r, err := c.routeEmail(ctx, fm.emails["M1"])
	if err != nil || r == nil || r.kind != portalKindGroup {
		t.Fatalf("group mail with a VIP: %+v %v", r, err)
	}
	// Their first mail alone creates the room.
	e := mkEmail("M2", "T2", "bob@example.net", []string{"me@example.org"}, nil)
	r, _ = c.routeEmail(ctx, e)
	if r == nil || r.portalID != "card:C2" {
		t.Fatalf("route %+v", r)
	}
	c.queueEmail(ctx, e, r, convertOpts{}, true)
	msg, ok := l.events[len(l.events)-1].(*simplevent.Message[*jmap.Email])
	if !ok || !msg.CreatePortal {
		t.Errorf("first mail does not create the VIP's room: %v", l.types())
	}
	// The room bridgev2 then creates has no metadata yet; it follows the card.
	portal := testPortal("card:C2", &PortalMetadata{})
	info, err := c.GetChatInfo(ctx, portal)
	if err != nil {
		t.Fatal(err)
	}
	info.ExtraUpdates(ctx, portal)
	if pm := portal.Metadata.(*PortalMetadata); pm.CardID != "C2" || pm.Kind != portalKindPerson {
		t.Errorf("new VIP room metadata %+v", pm)
	}
}

func TestSyncScopeAllCreatesNothing(t *testing.T) {
	c, _, l := vipFixture(t)
	c.Main.Config.SyncScope = SyncScopeAll
	_ = c.ensureVIPRooms(context.Background())
	if len(l.events) != 0 {
		t.Errorf("sync_scope all auto-created rooms: %v", l.types())
	}
}

// Fastmail keeps an "Autosaved" card beside the curated one, so one address
// can sit on two cards. The owner must not depend on map order: it picks the
// person key, which picks the room and the group key, and the ghost's name.
func TestSharedAddressOwnerIsStable(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(&jmap.Card{ID: "D-Pvb", UID: "uid-pea", Name: &jmap.CardName{Full: "Pea"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-Wew", UID: "uid-payton", Name: &jmap.CardName{Full: "Payton Example"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-b", UID: "uid-b", Name: &jmap.CardName{Full: "Second"}, Emails: map[string]jmap.CardEmail{"e": {Address: "dup@example.net"}}, Phones: map[string]jmap.CardPhone{"p": {Number: "+1 312 555 0101"}}})
	fm.addCard(&jmap.Card{ID: "D-a", UID: "uid-a", Name: &jmap.CardName{Full: "First"}, Emails: map[string]jmap.CardEmail{"e": {Address: "dup@example.net"}}, Phones: map[string]jmap.CardPhone{"p": {Number: "+1 312 555 0101"}}})
	addVIPs(fm, "uid-payton")
	if err := c.loadCards(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if p := c.dir.personFor("payton@example.net", ""); p.CardID != "D-Wew" || p.Name != "Payton Example" {
			t.Fatalf("round %d: payton owned by %s %q, want the VIP card D-Wew", i, p.CardID, p.Name)
		}
		if p := c.dir.personFor("dup@example.net", ""); p.CardID != "D-a" {
			t.Fatalf("round %d: dup owned by %s, want the lowest id D-a", i, p.CardID)
		}
		if p := c.dir.personForPhone("tel:+13125550101"); p == nil || p.CardID != "D-a" {
			t.Fatalf("round %d: phone owned by %v, want D-a", i, p)
		}
		// Any card change rebuilds the index.
		c.dir.update(nil, nil)
	}
}
