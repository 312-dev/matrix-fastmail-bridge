package connector

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// droppedPersonFixture is the live case of 2026-12-25: Dave wrote to Bob,
// Carol and the user, Bob answered without Dave, and much later the user
// starts a new thread with Bob and Carol alone, which is not bridged yet.
func droppedPersonFixture(t *testing.T) (*EmailClient, *jmap.Email) {
	t.Helper()
	c, fm, _, _ := outgoingFixture(t)
	capture(c)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	wide := mkEmail("K1", "TK", "dave@example.net", []string{"bob@example.net", "carol@example.net", "me@example.org"}, nil)
	wide.ReceivedAt = t0.Add(-48 * time.Hour)
	narrowed := mkEmail("K2", "TK", "bob@example.net", []string{"carol@example.net", "me@example.org"}, nil)
	narrowed.ReceivedAt = t0.Add(-47 * time.Hour)
	diary := mkEmail("D1", "TD", "me@example.org", []string{"bob@example.net", "carol@example.net"}, nil)
	for _, e := range []*jmap.Email{wide, narrowed, diary} {
		fm.addEmail(e)
	}
	return c, diary
}

// backfillGroup routes e as live mail and runs the first backfill of its
// group room, reporting the room's portal and the emails it got.
func backfillGroup(t *testing.T, c *EmailClient, e *jmap.Email) (*bridgev2.Portal, []string) {
	t.Helper()
	ctx := context.Background()
	r, err := c.routeEmail(ctx, e)
	if err != nil || r == nil || r.kind != portalKindGroup {
		t.Fatalf("route %+v %v", r, err)
	}
	if err = c.recordRoute(ctx, e, r); err != nil {
		t.Fatal(err)
	}
	portal := testPortal(r.portalID, &PortalMetadata{Kind: portalKindGroup, People: r.people})
	resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, Forward: true, Count: 50})
	if err != nil {
		t.Fatal(err)
	}
	return portal, ids(resp)
}

// History adds nobody to a group room: someone an old thread later left out
// is not a person newly CC'd, and their email stays out of the room.
func TestBackfillDoesNotAddSomeoneDroppedFromAThread(t *testing.T) {
	c, diary := droppedPersonFixture(t)
	portal, got := backfillGroup(t, c, diary)
	people, _ := c.store.groupPeople(context.Background(), portal.ID)
	if want := []string{"mailto:bob@example.net", "mailto:carol@example.net"}; !slices.Equal(people, want) {
		t.Errorf("people after backfill %v, want %v", people, want)
	}
	if fmt.Sprint(got) != "[K2 D1]" {
		t.Errorf("backfilled %v, want [K2 D1]", got)
	}
}

// The email left out is still bridged in the room of the people it was
// between, once that room exists.
func TestBackfillPutsDroppedPersonsMailInTheirOwnGroup(t *testing.T) {
	c, diary := droppedPersonFixture(t)
	backfillGroup(t, c, diary)
	all := mkEmail("A1", "TA", "dave@example.net", []string{"bob@example.net", "carol@example.net", "me@example.org"}, nil)
	c.API.(*fakeMail).addEmail(all)
	if _, got := backfillGroup(t, c, all); fmt.Sprint(got) != "[K1 A1]" {
		t.Errorf("backfilled %v, want [K1 A1]", got)
	}
}

// Live mail in the same thread still adds a person newly CC'd (ruling 9).
func TestLiveMailStillAddsNewlyCCdPerson(t *testing.T) {
	c, diary := droppedPersonFixture(t)
	portal, _ := backfillGroup(t, c, diary)
	r, err := c.routeEmail(context.Background(), mkEmail("D2", "TD", "bob@example.net", []string{"me@example.org", "carol@example.net"}, []string{"erin@example.net"}))
	if err != nil || r == nil || r.portalID != portal.ID || !slices.Equal(r.joined, []string{"mailto:erin@example.net"}) {
		t.Errorf("newly CC'd route %+v %v", r, err)
	}
}
