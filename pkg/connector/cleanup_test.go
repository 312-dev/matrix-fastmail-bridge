package connector

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/id"
)

// Rooms with nothing but state, made before rooms waited for content. The
// check asks the homeserver, since a room can hold messages the bridge's
// own table lost (a failed insert after the event was sent).
func TestCleanEmptyRooms(t *testing.T) {
	ctx := context.Background()
	c, _, out, bob := outgoingFixture(t)
	add := func(portalID, mxid, name string) {
		t.Helper()
		err := c.Main.Bridge.DB.Portal.Insert(ctx, &database.Portal{
			PortalKey: networkid.PortalKey{ID: networkid.PortalID(portalID), Receiver: "u1"},
			MXID:      id.RoomID(mxid), Name: name, Metadata: &PortalMetadata{Kind: portalKindGroup},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("group:empty", "!empty:example.org", "Alice and Carol")
	add("group:lost-rows", "!lost:example.org", "Dave and Erin")
	add("group:flaky", "!flaky:example.org", "Frank and Grace")
	if err := c.Main.Bridge.DB.Portal.Insert(ctx, &database.Portal{
		PortalKey: networkid.PortalKey{ID: "group:other-login", Receiver: "u2"},
		MXID:      "!other:example.org", Metadata: &PortalMetadata{Kind: portalKindGroup},
	}); err != nil {
		t.Fatal(err)
	}
	out.content = map[id.RoomID]bool{"!lost:example.org": true}
	out.failing = map[id.RoomID]bool{"!flaky:example.org": true}
	_ = bob // Bob's room has no events at all in the fake: empty too.

	report := c.cleanEmptyRooms(ctx, false)
	for _, want := range []string{"!empty:example.org (Alice and Carol)", "!room:example.org", "!flaky:example.org (Frank and Grace): not checked", "--apply"} {
		if !strings.Contains(report, want) {
			t.Errorf("dry run report lacks %q:\n%s", want, report)
		}
	}
	for _, not := range []string{"!lost:example.org", "!other:example.org"} {
		if strings.Contains(report, not) {
			t.Errorf("dry run lists %s:\n%s", not, report)
		}
	}
	if len(out.deleted) != 0 {
		t.Fatalf("dry run deleted %v", out.deleted)
	}

	c.cleanEmptyRooms(ctx, true)
	if got := strings.Join(out.deleted, " "); got != "!empty:example.org !room:example.org" {
		t.Errorf("deleted %q, want the two empty rooms only", got)
	}
}
