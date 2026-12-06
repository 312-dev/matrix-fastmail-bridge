package connector

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// Note to self: one of the user's own addresses is someone to chat with,
// like emailing yourself in Fastmail.

// selfSend is a note the user sent to own, as Fastmail keeps it: copy "S"
// in Sent and copy "I" delivered to the inbox, with one Message-ID.
func selfSend(fm *fakeMail, id, from, to string) {
	sent := mkEmail(id+"S", "T"+id, from, []string{to}, nil)
	sent.MailboxIDs = map[string]bool{"sent": true}
	sent.MessageID = []string{id + "@example.org"}
	in := mkEmail(id+"I", "T"+id, from, []string{to}, nil)
	in.MessageID = []string{id + "@example.org"}
	fm.addEmail(sent)
	fm.addEmail(in)
}

func TestResolveOwnAddressIsAPerson(t *testing.T) {
	c, fm := newTestClient(t)
	fm.identities = append(fm.identities, jmap.Identity{ID: "I3", Name: "Catch-all", Email: "*@wild.example"})
	// A card of the user's own does not name the note-to-self chat.
	fm.addCard(&jmap.Card{ID: "CME", Name: &jmap.CardName{Full: "My Card"}, Emails: map[string]jmap.CardEmail{"e": {Address: "me@example.org"}}})
	if err := c.refreshAccount(context.Background()); err != nil {
		t.Fatal(err)
	}
	for ident, want := range map[string]string{
		"me@example.org":           "Me",
		"mailto:Alias@Example.org": "Me",
		"Someone <me@example.org>": "Me",
		"anything@wild.example":    "Catch-all",
	} {
		p, err := c.resolvePerson(ident)
		if err != nil {
			t.Errorf("%q: %v", ident, err)
			continue
		}
		if p.Name != want || p.CardID != "" || len(p.Emails) != 1 || p.Emails[0] != normalizeAddress(ident) {
			t.Errorf("%q: %+v", ident, p)
		}
	}
}

func TestCreateSelfChatOnce(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	// The user's own card also lists Bob, and Bob's room was started first.
	fm.addCard(&jmap.Card{ID: "CME", Name: &jmap.CardName{Full: "My Card"}, Emails: map[string]jmap.CardEmail{
		"a": {Address: "me@example.org", Pref: 1}, "b": {Address: "bob@example.net", Pref: 2},
	}})
	_ = c.loadCards(ctx)
	card := startChat(t, c, "bob@example.net")

	self := startChat(t, c, "me@example.org")
	if self != "mailto:me@example.org" {
		t.Fatalf("self room %q", self)
	}
	if again := startChat(t, c, "Me <ME@example.org>"); again != self {
		t.Errorf("second create_dm made %q, want %q", again, self)
	}
	rows, _ := c.store.addresses(ctx, self)
	if len(rows) != 1 || rows[0].Address != "me@example.org" {
		t.Errorf("self room addresses %+v", rows)
	}
	// Bob is still found through his own address, not the user's.
	if p, _ := c.existingPersonPortal(ctx, c.dir.personFor("bob@example.net", "")); p != card {
		t.Errorf("bob's room %q, want %q", p, card)
	}
	// Other identities get no room until they are started.
	if p, _ := c.existingPersonPortal(ctx, c.selfPerson("alias@example.org")); p != "" {
		t.Errorf("alias has room %q", p)
	}

	// The ghost of the user's own address is the other party, and the user
	// is seated without a remote id, since here that ghost's id is the
	// login's own (GetUserID).
	info := c.personChatInfo(c.selfPerson("me@example.org"), "")
	m := info.Members
	if m.OtherUserID != "mailto:me@example.org" || len(m.MemberMap) != 2 {
		t.Fatalf("members %+v", m)
	}
	if g := m.MemberMap["mailto:me@example.org"]; g.IsFromMe || g.Sender != "mailto:me@example.org" {
		t.Errorf("ghost member %+v", g)
	}
	if u := m.MemberMap[""]; !u.IsFromMe || u.SenderLogin != c.UserLogin.ID {
		t.Errorf("user member %+v", u)
	}

	view, err := c.identifiersFor(ctx, testPortal(self, &PortalMetadata{Kind: portalKindPerson}))
	if err != nil {
		t.Fatal(err)
	}
	if view.Changeable || len(view.Theirs) != 1 || view.Theirs[0].URI != "mailto:me@example.org" {
		t.Errorf("identifiers %+v", view)
	}
}

func TestSelfSentMailRoutesToSelfRoom(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	// Not started: a note to self stays in Fastmail.
	if r, _ := c.routeEmail(ctx, mkEmail("M0", "T0", "me@example.org", []string{"me@example.org"}, nil)); r != nil {
		t.Errorf("note to self bridged before its room was started: %+v", r)
	}
	self := startChat(t, c, "me@example.org")
	for _, e := range []*jmap.Email{
		mkEmail("M1", "T1", "me@example.org", []string{"me@example.org"}, nil),
		mkEmail("M2", "T2", "alias@example.org", []string{"me@example.org"}, nil),
		mkEmail("M3", "T3", "me@example.org", []string{"alias@example.org"}, []string{"me@example.org"}),
	} {
		r, err := c.routeEmail(ctx, e)
		if err != nil || r == nil || r.portalID != self || !r.fromMe || !r.self {
			t.Errorf("%s: route %+v %v", e.ID, r, err)
		}
	}
	// Sent to an identity without a room: stays in Fastmail.
	if r, _ := c.routeEmail(ctx, mkEmail("M4", "T4", "me@example.org", []string{"alias@example.org"}, nil)); r != nil {
		t.Errorf("note to an unstarted address bridged: %+v", r)
	}
	// Someone else writing to the user is not a note to self.
	startChat(t, c, "bob@example.net")
	if r, _ := c.routeEmail(ctx, mkEmail("M5", "T5", "bob@example.net", []string{"me@example.org"}, nil)); r == nil || r.portalID == self || r.self {
		t.Errorf("bob's mail %+v", r)
	}
	if r, _ := c.routeEmail(ctx, mkEmail("M6", "T6", "stranger@example.net", []string{"me@example.org"}, nil)); r != nil {
		t.Errorf("stranger's mail %+v", r)
	}
}

func TestSelfPlusOthersRoutesAsBefore(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient(t)
	self := startChat(t, c, "me@example.org")
	bob := startChat(t, c, "bob@example.net")
	r, _ := c.routeEmail(ctx, mkEmail("M1", "T1", "me@example.org", []string{"me@example.org", "bob@example.net"}, nil))
	if r == nil || r.portalID != bob || r.self {
		t.Errorf("to self and bob: %+v", r)
	}
	r, _ = c.routeEmail(ctx, mkEmail("M2", "T2", "me@example.org", []string{"alias@example.org", "bob@example.net"}, []string{"carol@example.net"}))
	if r == nil || r.kind != portalKindGroup || r.portalID == self || len(r.people) != 2 {
		t.Errorf("to self, bob and carol: %+v", r)
	}
}

// Live, each note lands once: the inbox copy of one already bridged, and
// of one sent from the room itself, is dropped.
func TestSelfSentMailBridgedOnceLive(t *testing.T) {
	ctx := context.Background()
	c, fm, _, _ := outgoingFixture(t)
	l := capture(c)
	self := startChat(t, c, "me@example.org")
	portal := testPortal(self, &PortalMetadata{Kind: portalKindPerson})
	portal.MXID = "!self:example.org"
	if err := c.Main.Bridge.DB.Portal.Insert(ctx, portal.Portal); err != nil {
		t.Fatal(err)
	}
	selfSend(fm, "N1", "me@example.org", "me@example.org")
	if err := c.handleCreated(ctx, []string{"N1S", "N1I"}); err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for _, evt := range l.events {
		if m, ok := evt.(*simplevent.Message[*jmap.Email]); ok {
			msgs = append(msgs, fmt.Sprintf("%s>%s", m.ID, m.PortalKey.ID))
			if !m.Sender.IsFromMe {
				t.Errorf("note not the user's own: %+v", m.Sender)
			}
		}
	}
	if fmt.Sprint(msgs) != "[N1S>mailto:me@example.org]" {
		t.Errorf("messages %v", msgs)
	}

	// Sent from the room: to its own address, from the address the
	// send-from contract picks (send_handle).
	c.Main.Config.SendDelaySeconds = 0
	if code, v := handleCall(c, portal, http.MethodPut, `{"send_from":"mailto:alias@example.org"}`); code != 200 || v["their_address"] != "mailto:me@example.org" {
		t.Fatalf("send_handle PUT: %d %v", code, v)
	}
	// Its identifiers are fixed: the one own address, chosen from through
	// send_handle as in a group.
	for _, req := range [][2]string{
		{http.MethodPost, `{"uri":"mailto:dave@example.net"}`},
		{http.MethodPut, `{"send_from":"mailto:me@example.org"}`},
	} {
		if code, _ := call(c, portal, req[0], req[1]); code != http.StatusConflict {
			t.Errorf("identifiers %s in a note-to-self room: %d", req[0], code)
		}
	}
	if _, err := c.HandleMatrixMessage(ctx, matrixMsg(portal, "buy milk")); err != nil {
		t.Fatal(err)
	}
	d := fm.sent[len(fm.sent)-1]
	if len(d.To) != 1 || d.To[0].Email != "me@example.org" || len(d.CC) != 0 || d.From.Email != "alias@example.org" {
		t.Fatalf("draft from %+v to %+v cc %+v", d.From, d.To, d.CC)
	}
	echo := mkEmail("ECHO", "T-S1", "alias@example.org", []string{"me@example.org"}, nil)
	echo.MessageID = []string{d.MessageID}
	fm.addEmail(echo)
	before := len(l.events)
	if err := c.handleCreated(ctx, []string{"ECHO"}); err != nil {
		t.Fatal(err)
	}
	for _, evt := range l.events[before:] {
		if _, ok := evt.(*simplevent.Message[*jmap.Email]); ok {
			t.Errorf("inbox copy of a send from the room bridged: %+v", evt)
		}
	}
}

func TestSelfSentMailBackfill(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	selfSend(fm, "N1", "me@example.org", "me@example.org")
	selfSend(fm, "N2", "alias@example.org", "me@example.org")
	fm.addEmail(mkEmail("B1", "TB", "bob@example.net", []string{"me@example.org"}, nil))
	fm.addEmail(mkEmail("B2", "TC", "me@example.org", []string{"me@example.org", "bob@example.net"}, nil))
	self := startChat(t, c, "me@example.org")
	resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: testPortal(self, &PortalMetadata{Kind: portalKindPerson}), Forward: true, Count: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range resp.Messages {
		got[string(m.ID)[:2]] = true
		if !m.Sender.IsFromMe {
			t.Errorf("%s not the user's own", m.ID)
		}
	}
	if len(resp.Messages) != 2 || !got["N1"] || !got["N2"] {
		t.Errorf("backfill %v", ids(resp))
	}
	// The query itself asks only for mail from the user, so other people's
	// mail to the address is not paged through.
	q := fm.queries[len(fm.queries)-1].Filter
	if matchFilter(fm.emails["B1"], q) || !matchFilter(fm.emails["N2I"], q) {
		t.Errorf("self history query %+v", q)
	}
}
