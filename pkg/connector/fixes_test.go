package connector

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/id"
)

// threeGroups adds three past group threads with Bob, one hour apart.
func threeGroups(fm *fakeMail) {
	for i, other := range []string{"carol", "dave", "erin"} {
		e := mkEmail(fmt.Sprintf("G%d", i), fmt.Sprintf("TG%d", i), "bob@example.net", []string{"me@example.org", other + "@example.net"}, nil)
		e.ReceivedAt = t0.Add(time.Duration(i) * time.Hour)
		fm.addEmail(e)
	}
}

// Startup runs a pass from login and another from the first contact sync;
// together they must stay within max_new_group_rooms.
func TestDiscoveryPassesDoNotStack(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	c.Main.Config.MaxNewGroupRooms = 2
	threeGroups(fm)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = c.ensureRooms(ctx) }()
	}
	wg.Wait()
	_ = c.ensureRooms(ctx)
	if n := len(groupResyncs(l)); n != 2 {
		t.Fatalf("three passes created %d group rooms, want 2", n)
	}
	// A new person with a room is a reason for another pass.
	l.events = nil
	startChat(t, c, "zoe@example.net")
	_ = c.ensureRooms(ctx)
	if n := len(groupResyncs(l)); n != 1 {
		t.Errorf("pass after a new room created %d, want the remaining 1", n)
	}
}

// An email already in one room is never backfilled into another, even when
// routing would now send it there.
func TestBackfillSkipsEmailInAnotherRoom(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	startChat(t, c, "carol@example.net")
	bc := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	bcd := append(append([]string{}, bc...), personKey("", "dave@example.net"))
	roomA, roomB := groupPortalID(bc), groupPortalID(bcd)
	_ = c.store.putGroup(ctx, roomA, bc)
	_ = c.store.putGroup(ctx, roomB, bcd)
	e1 := mkEmail("E1", "T", "bob@example.net", []string{"me@example.org", "carol@example.net"}, nil)
	e2 := mkEmail("E2", "T", "carol@example.net", []string{"me@example.org", "bob@example.net", "dave@example.net"}, nil)
	e2.ReceivedAt = t0.Add(time.Hour)
	fm.addEmail(e1)
	fm.addEmail(e2)
	// E2 went to the three-person room; the thread is recorded for A.
	portalB := testPortal(roomB, &PortalMetadata{Kind: portalKindGroup, People: bcd})
	_ = c.Main.Bridge.DB.Portal.Insert(ctx, portalB.Portal)
	saveIncoming(t, c, portalB, e2)
	_ = c.store.putThread(ctx, "T", roomA)

	portalA := testPortal(roomA, &PortalMetadata{Kind: portalKindGroup, People: bc})
	resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{
		Portal: portalA, Forward: true, Count: 50,
		AnchorMessage: &database.Message{ID: "E1", Timestamp: e1.ReceivedAt},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Messages) != 0 {
		t.Errorf("forward backfill returned %v, already in another room", ids(resp))
	}
}

// Two backfills that route the same email differently must not both take it.
func TestEmailClaimedByOneRoom(t *testing.T) {
	ctx := context.Background()
	c, _, _, _ := outgoingFixture(t)
	if !c.claimEmail(ctx, "E1", "room-a") || !c.claimEmail(ctx, "E1", "room-a") {
		t.Fatal("first claim refused")
	}
	if c.claimEmail(ctx, "E1", "room-b") {
		t.Error("second room claimed the same email")
	}
}

// Ghost profiles are set by the bridge itself, one ghost at a time and once
// per pass, never by every room's own event queue.
func TestGhostProfilesNotInChatInfo(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	var mu sync.Mutex
	calls := map[string]int{}
	c.syncGhostFunc = func(ctx context.Context, p *person) {
		mu.Lock()
		calls[p.primary()]++
		mu.Unlock()
	}
	threeGroups(fm)
	if err := c.discoverGroupRooms(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range groupResyncs(l) {
		for uid, m := range r.ChatInfo.Members.MemberMap {
			if m.UserInfo != nil {
				t.Errorf("member %s carries a profile; bridgev2 would set it from every room at once", uid)
			}
		}
	}
	if calls["bob@example.net"] != 1 || calls["erin@example.net"] != 1 {
		t.Errorf("ghost syncs %v, want each person once", calls)
	}
	info := c.personChatInfo(c.dir.personFor("bob@example.net", ""), "")
	for uid, m := range info.Members.MemberMap {
		if m.UserInfo != nil {
			t.Errorf("person room member %s carries a profile", uid)
		}
	}
	_ = id.UserID("")
}
