package connector

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Seam ranks a room name it believes the network chose above one a bridge
// built from the members. Group names here are built (joinNames), so group
// rooms carry the marker the iMessage bridge uses for the same purpose.
func TestGeneratedGroupNameMarked(t *testing.T) {
	ctx := context.Background()
	c, _, out, person := outgoingFixture(t)
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	group := testPortal(groupPortalID(people), &PortalMetadata{Kind: portalKindGroup, People: people})
	group.MXID = "!group:example.org"
	c.publishRoomState(ctx, group)
	want := `!group:example.org dev.macoun.group_name {"generated":true}`
	if !slices.Contains(out.stateLog, want) {
		t.Fatalf("state events %v, want %s", out.stateLog, want)
	}
	n := len(out.stateLog)
	c.publishRoomState(ctx, group)
	if len(out.stateLog) != n {
		t.Errorf("marker resent: %v", out.stateLog[n:])
	}
	c.publishRoomState(ctx, person)
	for _, s := range out.stateLog[n:] {
		if strings.Contains(s, "dev.macoun.group_name") {
			t.Errorf("a person room is named by its contact, not generated: %s", s)
		}
	}
}

// Rooms made before the marker existed get it on the next start.
func TestGeneratedNameMarkerBackfilledOnStart(t *testing.T) {
	ctx := context.Background()
	c, _, out, _ := outgoingFixture(t)
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	group := testPortal(groupPortalID(people), &PortalMetadata{Kind: portalKindGroup, People: people})
	group.MXID = "!old-group:example.org"
	if err := c.Main.Bridge.DB.Portal.Insert(ctx, group.Portal); err != nil {
		t.Fatal(err)
	}
	c.markGeneratedNames(ctx)
	var got []string
	for _, s := range out.stateLog {
		if strings.Contains(s, "dev.macoun.group_name") {
			got = append(got, s)
		}
	}
	if len(got) != 1 || got[0] != `!old-group:example.org dev.macoun.group_name {"generated":true}` {
		t.Errorf("markers on start %v, want one on the group room", got)
	}
}
