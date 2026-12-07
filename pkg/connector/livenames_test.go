package connector

import (
	"context"
	"slices"
	"testing"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// The live case of 2026-12-06: a group room with Alice, Emily, Payton and
// Taylor. Payton's address is on two cards, "Pea" (D-Pvb) and his VIP card
// "Payton Adams" (D-Wew); Alice's is on her card (D-Wh3) and an unnamed one
// (DfQF); Taylor's card (Dgrc) has a name of one space. The room's stored
// people went through these sets, oldest row first:
var (
	livePeopleNow   = []string{"card:D-Wew", "card:D-Wfq", "card:D-Wh3", "card:Dgrc"}
	livePeopleStale = []string{"card:D-Pvb", "card:D-Wfq", "card:DfQF", "card:Dgrc"}
	livePeopleUnion = []string{"card:D-Pvb", "card:D-Wew", "card:D-Wfq", "card:D-Wh3", "card:DfQF", "card:Dgrc"}
)

const (
	liveRoomMXID = "!live-group:example.org"
	liveName     = "Alice, Emily, Payton and taylor@example.net"
	liveBadName  = "Alice, Emily, Payton, Pea, alice@example.net and taylor@example.net"
)

type liveGroup struct {
	c        *EmailClient
	fm       *fakeMail
	out      *fakeOutbox
	l        *eventLog
	portalID networkid.PortalID
	ghosts   *ghostSyncs
}

func liveCards(fm *fakeMail, withOldCards bool) {
	email := func(a string) map[string]jmap.CardEmail { return map[string]jmap.CardEmail{"e": {Address: a}} }
	fm.addCard(&jmap.Card{ID: "D-Wew", UID: "uid-payton", Name: &jmap.CardName{Full: "Payton Adams"}, Emails: email("payton@example.net")})
	fm.addCard(&jmap.Card{ID: "D-Wfq", UID: "uid-emily", Name: &jmap.CardName{Full: "Emily Adams"}, Emails: email("emily@example.net")})
	fm.addCard(&jmap.Card{ID: "D-Wh3", UID: "uid-alice", Name: &jmap.CardName{Full: "Alice Adams"}, Emails: email("alice@example.net")})
	fm.addCard(&jmap.Card{ID: "Dgrc", UID: "uid-taylor", Name: &jmap.CardName{Full: " "}, Emails: email("taylor@example.net")})
	if withOldCards {
		fm.addCard(&jmap.Card{ID: "D-Pvb", UID: "uid-pea", Name: &jmap.CardName{Full: "Pea"}, Emails: email("payton@example.net")})
		fm.addCard(&jmap.Card{ID: "DfQF", UID: "uid-alice-old", Emails: email("alice@example.net")})
	}
	addVIPs(fm, "uid-payton", "uid-alice", "uid-emily", "uid-taylor")
}

// liveGroupFixture builds the room with rows written in the order the live
// database holds them: the current set first, the stale set after it, and
// then each of rows (the union, for the state after the bad mail).
func liveGroupFixture(t *testing.T, withOldCards bool, rows ...[]string) *liveGroup {
	t.Helper()
	ctx := context.Background()
	c, fm, out, _ := outgoingFixture(t)
	c.Main.Bridge.BackgroundCtx = ctx
	liveCards(fm, withOldCards)
	if err := c.loadCards(ctx); err != nil {
		t.Fatal(err)
	}
	portalID := groupPortalID(livePeopleStale)
	for _, people := range append([][]string{livePeopleNow, livePeopleStale}, rows...) {
		if err := c.store.putGroup(ctx, portalID, people); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.store.putThread(ctx, "TL", portalID); err != nil {
		t.Fatal(err)
	}
	name := liveName
	if len(rows) > 0 {
		name = liveBadName
	}
	group := testPortal(portalID, &PortalMetadata{Kind: portalKindGroup, People: livePeopleStale, NameMarked: true})
	group.MXID = liveRoomMXID
	group.Name, group.NameSet = name, true
	if err := c.Main.Bridge.DB.Portal.Insert(ctx, group.Portal); err != nil {
		t.Fatal(err)
	}
	out.roomNames = map[string]string{liveRoomMXID: name}
	ghosts := &ghostSyncs{names: map[string][]string{}}
	c.syncGhostFunc = func(ctx context.Context, p *person) {
		ghosts.mu.Lock()
		ghosts.names[p.primary()] = append(ghosts.names[p.primary()], p.Name)
		ghosts.mu.Unlock()
	}
	return &liveGroup{c: c, fm: fm, out: out, l: capture(c), portalID: portalID, ghosts: ghosts}
}

// liveMail is Taylor's reply: a From display name of one space, and Payton
// as "Pea" on To.
func liveMail() *jmap.Email {
	e := mkEmail("L1", "TL", "taylor@example.net", []string{"me@example.org", "alice@example.net", "emily@example.net", "payton@example.net"}, nil)
	e.From[0].Name = " "
	e.To[1].Name = "thelegalnurse"
	e.To[3].Name = "Pea"
	return e
}

func (g *liveGroup) deliver(t *testing.T) *route {
	t.Helper()
	ctx := context.Background()
	e := liveMail()
	g.fm.addEmail(e)
	r, err := g.c.routeEmail(ctx, e)
	if err != nil || r == nil {
		t.Fatalf("route %+v %v", r, err)
	}
	if r.portalID != g.portalID {
		t.Fatalf("routed to %s, want %s", r.portalID, g.portalID)
	}
	if err = g.c.recordRoute(ctx, e, r); err != nil {
		t.Fatal(err)
	}
	g.c.queueEmail(ctx, e, r, convertOpts{joined: r.joined}, true)
	return r
}

// lastGhostName is the last name synced to addr's ghost, or "".
func (g *liveGroup) lastGhostName(t *testing.T, addr string) string {
	t.Helper()
	names := g.ghosts.get(addr)
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1]
}

func (g *liveGroup) assertFixed(t *testing.T, ctx context.Context, wantResync bool) {
	t.Helper()
	people, err := g.c.store.groupPeople(ctx, g.portalID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(people, livePeopleNow) {
		t.Errorf("stored people %v, want %v", people, livePeopleNow)
	}
	rs := groupResyncFor(g.l, string(g.portalID))
	if !wantResync {
		if rs != nil {
			t.Errorf("unexpected resync %+v", rs.ChatInfo)
		}
		return
	}
	if rs == nil || rs.ChatInfo == nil || rs.ChatInfo.Name == nil {
		t.Fatalf("no named resync for the room: %+v", rs)
	}
	if *rs.ChatInfo.Name != liveName {
		t.Errorf("room name %q, want %q", *rs.ChatInfo.Name, liveName)
	}
	var members []string
	for id := range rs.ChatInfo.Members.MemberMap {
		if a := addressFromUserID(id); a != "" && !g.c.isMine(a) {
			members = append(members, a)
		}
	}
	slices.Sort(members)
	want := []string{"alice@example.net", "emily@example.net", "payton@example.net", "taylor@example.net"}
	if !slices.Equal(members, want) {
		t.Errorf("members %v, want %v", members, want)
	}
}

// The connect resync records the current set over the stale one, and live
// mail that follows names one entry per person, and syncs no ghost with a
// non-owner card's name or a blank one.
func TestLiveMailAfterResyncNamesEachPersonOnce(t *testing.T) {
	ctx := context.Background()
	g := liveGroupFixture(t, true)
	g.c.resyncGroups(ctx)
	g.l.events = nil
	r := g.deliver(t)
	if !slices.Equal(r.people, livePeopleNow) || len(r.joined) != 0 {
		t.Errorf("route people %v joined %v, want %v and none", r.people, r.joined, livePeopleNow)
	}
	g.assertFixed(t, ctx, false)
	for addr, want := range map[string]string{"payton@example.net": "Payton Adams", "taylor@example.net": "taylor@example.net"} {
		if got := g.lastGhostName(t, addr); got != "" && got != want {
			t.Errorf("ghost %s synced as %q, want %q", addr, got, want)
		}
	}
}

// Live mail into a room whose stored people are stale (no resync ran since
// the cards changed) resolves each stored key to the address's current
// owner: one entry per person, ghosts named after the owning card, and the
// room's people re-recorded.
func TestLiveMailWithStalePeopleNamesEachPersonOnce(t *testing.T) {
	ctx := context.Background()
	g := liveGroupFixture(t, true)
	g.l.events = nil
	r := g.deliver(t)
	if !slices.Equal(r.people, livePeopleNow) || len(r.joined) != 0 {
		t.Errorf("route people %v joined %v, want %v and none", r.people, r.joined, livePeopleNow)
	}
	g.assertFixed(t, ctx, true)
	if got := g.lastGhostName(t, "payton@example.net"); got != "Payton Adams" {
		t.Errorf("Payton's ghost synced as %q, want Payton Adams", got)
	}
	if got := g.lastGhostName(t, "taylor@example.net"); got != "" {
		info := g.c.userInfoFor(g.c.dir.personFor("taylor@example.net", ""))
		if *info.Name != "taylor@example.net" {
			t.Errorf("Taylor's ghost name %q, want taylor@example.net", *info.Name)
		}
	}
}

// Restarting the bridge repairs a room left with the six-key union and the
// ghosts named "Pea" and " ": the connect resync (resyncGroups, then
// resyncGhosts) renames the room, re-records its people and renames both
// ghosts. The old cards may still exist or be gone.
func TestConnectRepairsLiveRoomAndGhosts(t *testing.T) {
	for _, withOld := range []bool{true, false} {
		t.Run(map[bool]string{true: "old cards kept", false: "old cards deleted"}[withOld], func(t *testing.T) {
			ctx := context.Background()
			g := liveGroupFixture(t, withOld, livePeopleUnion)
			for addr, name := range map[string]string{"payton@example.net": "Pea", "taylor@example.net": " ", "alice@example.net": "Alice Adams", "emily@example.net": "Emily Adams"} {
				if err := g.c.Main.Bridge.DB.Ghost.Insert(ctx, &database.Ghost{ID: makeUserID(addr), Name: name, NameSet: true, Metadata: &GhostMetadata{}}); err != nil {
					t.Fatal(err)
				}
			}
			g.l.events = nil
			g.c.resyncGroups(ctx)
			g.c.resyncGhosts(ctx)
			g.assertFixed(t, ctx, true)
			if got := g.ghosts.get("payton@example.net"); !slices.Equal(got, []string{"Payton Adams"}) {
				t.Errorf("Payton's ghost synced %q, want Payton Adams", got)
			}
			if got := g.ghosts.get("taylor@example.net"); len(got) != 1 || *g.c.userInfoFor(&person{Emails: []string{"taylor@example.net"}, Name: got[0]}).Name != "taylor@example.net" {
				t.Errorf("Taylor's ghost synced %q, want a name that falls back to taylor@example.net", got)
			}
			if got := g.ghosts.get("alice@example.net"); len(got) != 0 {
				t.Errorf("Alice's ghost synced %q, want no change", got)
			}
			// A second restart has nothing to change.
			row, _ := g.c.Main.Bridge.DB.Portal.GetByKey(ctx, g.c.portalKey(g.portalID))
			row.Name = liveName
			_ = g.c.Main.Bridge.DB.Portal.Update(ctx, row)
			g.out.roomNames[liveRoomMXID] = liveName
			g.l.events = nil
			g.c.resyncGroups(ctx)
			if len(g.l.events) != 0 {
				t.Errorf("second pass queued %d events", len(g.l.events))
			}
		})
	}
}

// A name that is empty after trimming is never a ghost's name: a card named
// " ", or a card without a name and a From display name of " ", falls back
// to the address.
func TestBlankNamesFallBackToAddress(t *testing.T) {
	c, fm := newTestClient(t)
	fm.addCard(&jmap.Card{ID: "Dgrc", Name: &jmap.CardName{Full: " "}, Emails: map[string]jmap.CardEmail{"e": {Address: "taylor@example.net"}}})
	fm.addCard(&jmap.Card{ID: "Dnone", Emails: map[string]jmap.CardEmail{"e": {Address: "noname@example.net"}}})
	fm.addCard(&jmap.Card{ID: "Dcomp", Name: &jmap.CardName{Components: []jmap.CardNameComponent{{Kind: "given", Value: " "}}}, Emails: map[string]jmap.CardEmail{"e": {Address: "comp@example.net"}}})
	if err := c.loadCards(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ addr, header string }{
		{"taylor@example.net", ""},
		{"taylor@example.net", " "},
		{"noname@example.net", " "},
		{"noname@example.net", "\t"},
		{"comp@example.net", ""},
		{"bare@example.net", " "},
	} {
		p := c.dir.personFor(tc.addr, tc.header)
		if got := *c.userInfoFor(p).Name; got != tc.addr {
			t.Errorf("personFor(%q, %q) ghost name %q, want %q", tc.addr, tc.header, got, tc.addr)
		}
		if got := shortName(p); got != tc.addr {
			t.Errorf("personFor(%q, %q) short name %q, want %q", tc.addr, tc.header, got, tc.addr)
		}
	}
	p, err := c.resolvePerson(`" " <noname@example.net>`)
	if err != nil {
		t.Fatal(err)
	}
	if got := *c.userInfoFor(p).Name; got != "noname@example.net" {
		t.Errorf("create_dm with a blank name: ghost name %q", got)
	}
}

// Two rows written for one room: the later write is the room's people even
// when its set was recorded for the room before.
func TestPutGroupLatestWins(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	a, b := []string{"card:A", "card:B"}, []string{"card:A", "card:C"}
	for _, people := range [][]string{a, b, a} {
		if err := c.store.putGroup(ctx, "group:x", people); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.store.groupPeople(ctx, "group:x")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, a) {
		t.Errorf("groupPeople %v, want %v", got, a)
	}
	if id, _ := c.store.portalForGroup(ctx, groupKey(b)); id != "group:x" {
		t.Errorf("earlier set no longer routes to the room: %q", id)
	}
}

// bridgev2 asks GetChatInfo for a room's info (a portal sync) with the
// people in the portal's metadata, which can still be the stale union.
func TestGetChatInfoNamesEachPersonOnce(t *testing.T) {
	ctx := context.Background()
	g := liveGroupFixture(t, true, livePeopleUnion)
	row, err := g.c.Main.Bridge.DB.Portal.GetByKey(ctx, g.c.portalKey(g.portalID))
	if err != nil {
		t.Fatal(err)
	}
	row.Metadata.(*PortalMetadata).People = livePeopleUnion
	info, err := g.c.GetChatInfo(ctx, g.c.loadedPortal(ctx, row))
	if err != nil {
		t.Fatal(err)
	}
	if info.Name == nil {
		t.Fatal("no name")
	}
	if *info.Name != liveName {
		t.Errorf("name %q, want %q", *info.Name, liveName)
	}
}
