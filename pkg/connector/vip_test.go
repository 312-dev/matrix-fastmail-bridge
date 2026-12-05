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
	c, _, l := vipFixture(t)
	startChat(t, c, "bob@example.net") // already started by hand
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

func TestSyncScopeAllCreatesNothing(t *testing.T) {
	c, _, l := vipFixture(t)
	c.Main.Config.SyncScope = SyncScopeAll
	_ = c.ensureVIPRooms(context.Background())
	if len(l.events) != 0 {
		t.Errorf("sync_scope all auto-created rooms: %v", l.types())
	}
}
