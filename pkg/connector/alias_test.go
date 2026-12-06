package connector

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// aliasForward is mail forwarded by addy.io from sender to the alias
// box@wild.example, as addy.io sends it: From rewritten to the reply
// address alias+sender@aliasdomain (with sender's @ as =), and the real
// sender in X-AnonAddy-Original-Sender.
func aliasForward(id, sender string) *jmap.Email {
	from := "box+" + strings.Replace(sender, "@", "=", 1) + "@wild.example"
	e := mkEmail(id, "T"+id, from, []string{"box@wild.example"}, nil)
	e.AnonAddySender = sender
	e.AnonAddyFrom = "Shop <" + sender + ">"
	return e
}

func withWildcard(t *testing.T, c *EmailClient, fm *fakeMail) {
	t.Helper()
	fm.identities = append(fm.identities, jmap.Identity{ID: "I3", Name: "Catch-all", Email: "*@wild.example"})
	if err := c.refreshAccount(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Ruling 23 amendment (Grayson, 2026-12-06): mail an alias service
// forwarded is someone else's, not a note to self, and is not bridged at
// all, even from an address the user can send as and to a note-to-self
// room's address. Found live: addy.io forwards to the catch-all domain
// filled a note-to-self room.
func TestAliasForwardsAreNotBridged(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	withWildcard(t, c, fm)
	startChat(t, c, "box@wild.example")
	startChat(t, c, "bob@example.net")
	if r, _ := c.routeEmail(ctx, aliasForward("F1", "hello@shop.example")); r != nil {
		t.Errorf("addy.io forward routed to %+v", r)
	}
	// Forwarded from someone with a room: still not bridged.
	if r, _ := c.routeEmail(ctx, aliasForward("F2", "bob@example.net")); r != nil {
		t.Errorf("addy.io forward from bob routed to %+v", r)
	}
	// A real note from the same address space still is one.
	if r, _ := c.routeEmail(ctx, mkEmail("N1", "TN1", "box@wild.example", []string{"box@wild.example"}, nil)); r == nil || !r.self {
		t.Errorf("note to self routed to %+v", r)
	}
}

// bridgedEarlier puts an email into the room as the bridge did before
// forwards were left out and the user's mail had one sender: a Matrix
// event, its message row under the From address's own ghost, and its
// email_room and thread rows.
func bridgedEarlier(t *testing.T, tb *testBridge, room id.RoomID, e *jmap.Email) id.EventID {
	t.Helper()
	ctx := context.Background()
	tb.mail.addEmail(e)
	portal, err := tb.br.GetPortalByMXID(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	evtID := tb.hs.record(room, "@me:example.org", event.EventMessage, &event.Content{Parsed: &event.MessageEventContent{Body: e.ID}}, e.ReceivedAt)
	if err = tb.br.DB.Message.Insert(ctx, &database.Message{
		ID: makeMessageID(e.ID), PartID: partText, MXID: evtID, Room: portal.PortalKey,
		SenderID: makeUserID(firstAddress(e.From)), Timestamp: e.ReceivedAt,
		Metadata: &MessageMetadata{ThreadID: e.ThreadID, FromMe: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = tb.c.store.claimEmail(ctx, e.ID, portal.ID); err != nil {
		t.Fatal(err)
	}
	if err = tb.c.store.putThread(ctx, e.ThreadID, portal.ID); err != nil {
		t.Fatal(err)
	}
	return evtID
}

// clean-alias-mail removes forwards bridged before they were left out:
// their events are redacted, their rows dropped and the aliases' ghosts
// leave the room. Real notes to self, and mail Fastmail no longer has (so
// cannot be checked), stay.
func TestCleanAliasMail(t *testing.T) {
	ctx := context.Background()
	tb := newTestBridge(t, nil, nil)
	withWildcard(t, tb.c, tb.mail.fakeMail)
	note := mkEmail("N1", "TN1", "box@wild.example", []string{"box@wild.example"}, nil)
	tb.mail.addEmail(note)
	resp := <-createDM(tb, "box@wild.example")
	room := resp.DMRoomID
	waitFor(t, "the note to self", func() bool { return len(tb.hs.messages(room)) == 1 })
	noteEvt := tb.hs.messages(room)[0].EventID

	f1, f2 := aliasForward("F1", "hello@shop.example"), aliasForward("F2", "news@paper.example")
	f1.ReceivedAt, f2.ReceivedAt = t0.Add(time.Hour), t0.Add(2*time.Hour)
	ev1, ev2 := bridgedEarlier(t, tb, room, f1), bridgedEarlier(t, tb, room, f2)
	gone := aliasForward("F3", "old@gone.example")
	bridgedEarlier(t, tb, room, gone)
	delete(tb.mail.emails, "F3")
	// Written by the user from another address at the wildcard domain: a
	// real note, whatever its sender id.
	own := mkEmail("N2", "TN2", "box+lists@wild.example", []string{"box@wild.example"}, nil)
	own.ReceivedAt = t0.Add(3 * time.Hour)
	bridgedEarlier(t, tb, room, own)

	sentBefore := len(tb.hs.sent())
	report := tb.c.cleanAliasMail(ctx, false)
	for _, want := range []string{"2 forwarded email(s)", "hello@shop.example", "news@paper.example", "--apply", "F3", "not marked as forwarded:\n!room1:example.org: N2"} {
		if !strings.Contains(report, want) {
			t.Errorf("dry run report lacks %q:\n%s", want, report)
		}
	}
	if len(tb.hs.sent()) != sentBefore {
		t.Fatal("dry run changed the room")
	}

	report = tb.c.cleanAliasMail(ctx, true)
	var redacted []id.EventID
	var left []string
	for _, e := range tb.hs.sent()[sentBefore:] {
		switch e.Type {
		case event.EventRedaction:
			redacted = append(redacted, e.Content.AsRedaction().Redacts)
		case event.StateMember:
			if e.Content.AsMember().Membership == event.MembershipLeave {
				left = append(left, e.StateKey)
			}
		}
	}
	slices.Sort(redacted)
	want := []id.EventID{ev1, ev2}
	slices.Sort(want)
	if !slices.Equal(redacted, want) {
		t.Errorf("redacted %v, want %v (note %s must stay)\n%s", redacted, want, noteEvt, report)
	}
	slices.Sort(left)
	wantLeft := []string{
		string(tb.hs.FormatGhostMXID(makeUserID("box+hello=shop.example@wild.example"))),
		string(tb.hs.FormatGhostMXID(makeUserID("box+news=paper.example@wild.example"))),
	}
	if !slices.Equal(left, wantLeft) {
		t.Errorf("ghosts removed %v, want %v", left, wantLeft)
	}
	for _, e := range []*jmap.Email{f1, f2} {
		if row, _ := tb.br.DB.Message.GetFirstPartByID(ctx, "u1", makeMessageID(e.ID)); row != nil {
			t.Errorf("%s still has a message row", e.ID)
		}
		if owner, _ := tb.c.store.emailRoom(ctx, e.ID); owner != "" {
			t.Errorf("%s still claimed by %s", e.ID, owner)
		}
		if p, _ := tb.c.store.portalForThread(ctx, e.ThreadID); p != "" {
			t.Errorf("thread %s still points at %s", e.ThreadID, p)
		}
	}
	for _, kept := range []string{"N1", "N2", "F3"} {
		if row, _ := tb.br.DB.Message.GetFirstPartByID(ctx, "u1", makeMessageID(kept)); row == nil {
			t.Errorf("%s was removed", kept)
		}
	}
	if again := tb.c.cleanAliasMail(ctx, false); !strings.Contains(again, "No forwarded mail") {
		t.Errorf("second run:\n%s", again)
	}
}
