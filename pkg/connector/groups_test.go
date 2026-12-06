package connector

import (
	"context"
	"fmt"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

func groupResyncs(l *eventLog) []*simplevent.ChatResync {
	var out []*simplevent.ChatResync
	for _, e := range l.events {
		if r, ok := e.(*simplevent.ChatResync); ok && isGroupPortal(r.PortalKey.ID) {
			out = append(out, r)
		}
	}
	return out
}

// Ruling 9 with history: a bridged person's past group threads get their
// group room at sync, not only when new mail arrives, and its backfill
// holds the thread.
func TestDiscoverHistoricalGroupThreads(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	family := mkEmail("F1", "TF", "bob@example.net", []string{"me@example.org", "carol@example.net", "dave@example.net"}, nil)
	family.ReceivedAt = t0.Add(-48 * time.Hour)
	reply := mkEmail("F2", "TF", "me@example.org", []string{"bob@example.net", "carol@example.net", "dave@example.net"}, nil)
	reply.ReceivedAt = t0.Add(-47 * time.Hour)
	list := mkEmail("L1", "TL", "bob@example.net", []string{"me@example.org", "erin@example.net"}, nil)
	list.ListID = "<family.lists.example.net>"
	bcc := mkEmail("B1", "TB", "bob@example.net", []string{"frank@example.net", "gina@example.net"}, nil)
	stranger := mkEmail("S1", "TS", "harry@example.net", []string{"me@example.org", "ivy@example.net"}, nil)
	for _, e := range []*jmap.Email{family, reply, list, bcc, stranger} {
		fm.addEmail(e)
	}

	if err := c.discoverGroupRooms(ctx); err != nil {
		t.Fatal(err)
	}
	rs := groupResyncs(l)
	if len(rs) != 1 {
		t.Fatalf("group rooms %d, want 1 (events %v)", len(rs), l.types())
	}
	r := rs[0]
	if !r.CreatePortal || !r.ChatInfo.CanBackfill || len(r.ChatInfo.Members.MemberMap) != 4 {
		t.Errorf("resync %+v members %d", r.EventMeta, len(r.ChatInfo.Members.MemberMap))
	}
	people, _ := c.store.groupPeople(ctx, r.PortalKey.ID)
	if len(people) != 3 {
		t.Errorf("people %v", people)
	}
	// The room's backfill finds the thread.
	portal := testPortal(r.PortalKey.ID, &PortalMetadata{Kind: portalKindGroup, People: people})
	resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, Forward: true, Count: 50})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids(resp)) != "[F1 F2]" {
		t.Errorf("group backfill %v", ids(resp))
	}
	// A second sync creates nothing new.
	l.events = nil
	_ = c.discoverGroupRooms(ctx)
	if len(groupResyncs(l)) != 0 {
		t.Error("group room created twice")
	}
}

// The cap keeps the newest-active groups.
func TestDiscoverGroupCap(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.Main.Config.MaxNewGroupRooms = 2
	for i, other := range []string{"carol", "dave", "erin"} {
		e := mkEmail(fmt.Sprintf("G%d", i), fmt.Sprintf("TG%d", i), "bob@example.net", []string{"me@example.org", other + "@example.net"}, nil)
		e.ReceivedAt = t0.Add(time.Duration(i) * time.Hour)
		fm.addEmail(e)
	}
	_ = c.discoverGroupRooms(ctx)
	rs := groupResyncs(l)
	if len(rs) != 2 {
		t.Fatalf("created %d, want 2", len(rs))
	}
	got := map[string]bool{}
	for _, r := range rs {
		people, _ := c.store.groupPeople(ctx, r.PortalKey.ID)
		for _, p := range people {
			got[p] = true
		}
	}
	if got[personKey("", "carol@example.net")] || !got[personKey("", "erin@example.net")] || !got[personKey("", "dave@example.net")] {
		t.Errorf("kept %v, want the two newest (dave, erin)", got)
	}
}

func TestDiscoverRespectsMaxAge(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.Main.Config.Backfill.maxAge = time.Hour
	nowFunc = func() time.Time { return t0 }
	defer func() { nowFunc = time.Now }()
	old := mkEmail("O1", "TO", "bob@example.net", []string{"me@example.org", "carol@example.net"}, nil)
	old.ReceivedAt = t0.Add(-2 * time.Hour)
	fm.addEmail(old)
	_ = c.discoverGroupRooms(ctx)
	if len(groupResyncs(l)) != 0 {
		t.Error("group outside max_age created")
	}
}

func TestDiscoverOffWithoutGroupThreads(t *testing.T) {
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.Main.Config.BridgeGroupThreads = false
	fm.addEmail(mkEmail("G1", "TG", "bob@example.net", []string{"me@example.org", "carol@example.net"}, nil))
	_ = c.discoverGroupRooms(context.Background())
	if len(groupResyncs(l)) != 0 {
		t.Error("bridge_group_threads off still creates group rooms")
	}
}

// A VIP card holding only the user's own addresses gets no room: mail to
// it is mail to the user.
func TestVIPWithOnlyOwnAddressesGetsNoRoom(t *testing.T) {
	c, fm, l := vipFixture(t)
	fm.addCard(&jmap.Card{ID: "C9", UID: "uid-self", Name: &jmap.CardName{Full: "Everyone"}, Emails: map[string]jmap.CardEmail{"e": {Address: "alias@example.org"}}})
	addVIPs(fm, "uid-alice", "uid-self")
	_ = c.loadCards(context.Background())
	_ = c.ensureVIPRooms(context.Background())
	for _, e := range l.events {
		if e.(*simplevent.ChatResync).PortalKey.ID == "card:C9" {
			t.Error("room created for a card of the user's own address")
		}
	}
}

// backfillEach runs the first forward backfill of each discovered group
// room in the order discovery queued them, as bridgev2 does, and reports
// the rooms that got nothing.
func backfillEach(t *testing.T, c *EmailClient, rs []*simplevent.ChatResync) []string {
	t.Helper()
	ctx := context.Background()
	var empty []string
	for _, r := range rs {
		people, _ := c.store.groupPeople(ctx, r.PortalKey.ID)
		portal := testPortal(r.PortalKey.ID, &PortalMetadata{Kind: portalKindGroup, People: people})
		resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, Forward: true, Count: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Messages) == 0 {
			empty = append(empty, fmt.Sprint(people))
		}
	}
	return empty
}

// A thread whose people change (someone newly CC'd) is one group room, as
// it is live: discovery must not also create a room for the earlier set of
// people, whose backfill would find the thread already in the other room.
func TestDiscoverThreadWithNewlyCCdPersonIsOneRoom(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	first := mkEmail("C1", "TC", "bob@example.net", []string{"me@example.org", "carol@example.net", "dave@example.net"}, nil)
	first.ReceivedAt = t0.Add(-3 * time.Hour)
	widened := mkEmail("C2", "TC", "carol@example.net", []string{"me@example.org", "bob@example.net", "dave@example.net"}, []string{"erin@example.net"})
	widened.ReceivedAt = t0.Add(-2 * time.Hour)
	fm.addEmail(first)
	fm.addEmail(widened)

	if err := c.discoverGroupRooms(ctx); err != nil {
		t.Fatal(err)
	}
	rs := groupResyncs(l)
	if empty := backfillEach(t, c, rs); len(empty) > 0 {
		t.Errorf("%d group rooms created, empty after backfill: %v", len(rs), empty)
	}
	if len(rs) != 1 {
		t.Errorf("group rooms %d, want 1", len(rs))
	}
}

// Mail already bridged into another room is not bridged again, so it does
// not call for a new group room either.
func TestDiscoverSkipsMailInAnotherRoom(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	e := mkEmail("D1", "TD", "bob@example.net", []string{"me@example.org", "carol@example.net", "dave@example.net"}, nil)
	fm.addEmail(e)
	if _, err := c.store.claimEmail(ctx, "D1", "group:elsewhere"); err != nil {
		t.Fatal(err)
	}
	if err := c.discoverGroupRooms(ctx); err != nil {
		t.Fatal(err)
	}
	rs := groupResyncs(l)
	if empty := backfillEach(t, c, rs); len(empty) > 0 {
		t.Errorf("%d group rooms created, empty after backfill: %v", len(rs), empty)
	}
}

// The same, when the earlier people also have a newer thread of their own:
// their room is backfilled first and must not take the widened thread from
// the room created for it.
func TestDiscoverWidenedThreadKeepsItsRoom(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	first := mkEmail("C1", "TC", "bob@example.net", []string{"me@example.org", "carol@example.net", "dave@example.net"}, nil)
	first.ReceivedAt = t0.Add(-3 * time.Hour)
	widened := mkEmail("C2", "TC", "carol@example.net", []string{"me@example.org", "bob@example.net", "dave@example.net"}, []string{"erin@example.net"})
	widened.ReceivedAt = t0.Add(-2 * time.Hour)
	other := mkEmail("C3", "TO", "dave@example.net", []string{"me@example.org", "bob@example.net", "carol@example.net"}, nil)
	other.ReceivedAt = t0.Add(-1 * time.Hour)
	for _, e := range []*jmap.Email{first, widened, other} {
		fm.addEmail(e)
	}
	if err := c.discoverGroupRooms(ctx); err != nil {
		t.Fatal(err)
	}
	rs := groupResyncs(l)
	if len(rs) != 2 {
		t.Fatalf("group rooms %d, want 2", len(rs))
	}
	if empty := backfillEach(t, c, rs); len(empty) > 0 {
		t.Errorf("empty after backfill: %v", empty)
	}
}
