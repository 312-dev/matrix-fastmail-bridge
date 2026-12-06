package connector

// Ruling 5a's controls on a waiting email: the bridge bot's ⏳, 📤 and ❌,
// the pending state event and the capabilities state event.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

var controlKeys = []string{"⏳", "❌", "📤"} // sorted, as reactionsOn returns them

func userReaction(portal *bridgev2.Portal, target id.EventID, key string) *bridgev2.MatrixReaction {
	evtCounter++
	content := &event.ReactionEventContent{RelatesTo: event.RelatesTo{Type: event.RelAnnotation, EventID: target, Key: key}}
	return &bridgev2.MatrixReaction{MatrixEventBase: bridgev2.MatrixEventBase[*event.ReactionEventContent]{
		Event: &event.Event{
			ID: id.EventID("$r" + strings.Repeat("y", evtCounter)), Sender: "@me:example.org", RoomID: portal.MXID,
			Type: event.EventReaction, Content: event.Content{Parsed: content},
		},
		Content: content,
		Portal:  portal,
	}}
}

// react runs a user's reaction through both connector hooks, as bridgev2
// does, and returns the hook's error.
func react(t *testing.T, c *EmailClient, r *bridgev2.MatrixReaction) error {
	t.Helper()
	ctx := context.Background()
	if _, err := c.PreHandleMatrixReaction(ctx, r); err != nil {
		t.Fatal(err)
	}
	_, err := c.HandleMatrixReaction(ctx, r)
	return err
}

type pendingState struct {
	SendAt *int64       `json:"send_at"`
	Events []id.EventID `json:"events"`
}

func lastPendingState(t *testing.T, out *fakeOutbox, roomID id.RoomID) (pendingState, int) {
	t.Helper()
	all := out.statesOf(roomID, "net.graysons.email.pending")
	if len(all) == 0 {
		t.Fatal("no pending state event sent")
	}
	var ps pendingState
	if err := json.Unmarshal([]byte(all[len(all)-1]), &ps); err != nil {
		t.Fatal(err)
	}
	return ps, len(all)
}

func TestWaitingMessageGetsThreeReactions(t *testing.T) {
	ctx := context.Background()
	c, _, out, portal := outgoingFixture(t)
	m1 := matrixMsg(portal, "on my way")
	if _, err := c.HandleMatrixMessage(ctx, m1); err != nil {
		t.Fatal(err)
	}
	if got := out.reactionsOn(m1.Event.ID); !slices.Equal(got, controlKeys) {
		t.Errorf("bot reactions %v, want %v", got, controlKeys)
	}
}

// One set per waiting email: it moves to the newest line, and goes on send.
func TestGroupedMessagesMoveReactions(t *testing.T) {
	ctx := context.Background()
	c, _, out, portal := outgoingFixture(t)
	m1, m2 := matrixMsg(portal, "Running late"), matrixMsg(portal, "be there at 7")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	_, _ = c.HandleMatrixMessage(ctx, m2)
	if got := out.reactionsOn(m1.Event.ID); len(got) != 0 {
		t.Errorf("older line kept %v", got)
	}
	if got := out.reactionsOn(m2.Event.ID); !slices.Equal(got, controlKeys) {
		t.Errorf("newest line has %v, want %v", got, controlKeys)
	}
	if n := out.pendingReactions(); n != 3 {
		t.Errorf("%d bot reactions in the room, want 3", n)
	}
	// Deleting the newest line moves the set back to the one left.
	t2, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m2.Event.ID)
	_ = c.HandleMatrixMessageRemove(ctx, &bridgev2.MatrixMessageRemove{
		MatrixEventBase: bridgev2.MatrixEventBase[*event.RedactionEventContent]{Portal: portal, Event: &event.Event{ID: "$redact"}},
		TargetMessage:   t2,
	})
	if got := out.reactionsOn(m1.Event.ID); !slices.Equal(got, controlKeys) || out.pendingReactions() != 3 {
		t.Errorf("after deleting the newest line: %v on the older, %d in the room", got, out.pendingReactions())
	}
}

// 📤 on any line of the waiting email sends all of it at once.
func TestSendNowReaction(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	m1, m2 := matrixMsg(portal, "Running late"), matrixMsg(portal, "be there at 7")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	_, _ = c.HandleMatrixMessage(ctx, m2)
	r := userReaction(portal, m1.Event.ID, "📤")
	if err := react(t, c, r); err != nil {
		t.Fatal(err)
	}
	if len(fm.sent) != 1 || fm.sent[0].TextBody != "Running late\nbe there at 7" {
		t.Fatalf("sent %+v", fm.sent)
	}
	if out.get(m1.Event.ID) != "ok" || out.get(m2.Event.ID) != "ok" || out.pendingReactions() != 0 {
		t.Errorf("statuses %q %q, %d bot reactions left", out.get(m1.Event.ID), out.get(m2.Event.ID), out.pendingReactions())
	}
	if slices.Contains(out.redacted, r.Event.ID) {
		t.Error("the user's own 📤 was redacted")
	}
}

// ❌ cancels the whole waiting email: failed statuses, a notice with the
// text and file names, and the bot's reactions gone.
func TestCancelReaction(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	m1 := matrixMsg(portal, "never <mind>")
	m2 := matrixMsg(portal, "plan.pdf")
	m2.Content.MsgType = event.MsgFile
	m2.Content.URL = "mxc://example.org/plan"
	_, _ = c.HandleMatrixMessage(ctx, m1)
	_, _ = c.HandleMatrixMessage(ctx, m2)
	r := userReaction(portal, m2.Event.ID, "❌")
	_ = react(t, c, r)
	time.Sleep(20 * time.Millisecond)
	if len(fm.sent) != 0 {
		t.Fatalf("sent %d", len(fm.sent))
	}
	for _, m := range []*bridgev2.MatrixMessage{m1, m2} {
		if got := out.get(m.Event.ID); got != "FAIL_PERMANENT Cancelled" {
			t.Errorf("status of %s %q, want failed with Cancelled", m.Event.ID, got)
		}
		if row, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m.Event.ID); row != nil {
			t.Error("cancelled row kept")
		}
	}
	if out.pendingReactions() != 0 || slices.Contains(out.redacted, r.Event.ID) {
		t.Errorf("%d bot reactions left; redacted %v", out.pendingReactions(), out.redacted)
	}
	if len(out.notices) != 1 {
		t.Fatalf("%d notices", len(out.notices))
	}
	n := out.notices[0]
	wantBody := "Cancelled. Not sent.\n```\nnever <mind>\n```\n- plan.pdf"
	wantHTML := "<p>Cancelled. Not sent.</p><pre><code>never &lt;mind&gt;</code></pre><ul><li>plan.pdf</li></ul>"
	if n.MsgType != event.MsgNotice || n.Body != wantBody || n.Format != event.FormatHTML || n.FormattedBody != wantHTML {
		t.Errorf("notice %+v\nwant body %q\nwant html %q", n, wantBody, wantHTML)
	}
}

// The cancel command takes the same path as ❌.
func TestCancelCommandPostsNotice(t *testing.T) {
	ctx := context.Background()
	c, _, out, portal := outgoingFixture(t)
	m1 := matrixMsg(portal, "scrap this")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	c.cmdCancel(ctx, portal)
	if len(out.notices) != 1 || out.notices[0].Body != "Cancelled. Not sent.\n```\nscrap this\n```" || out.get(m1.Event.ID) != "FAIL_PERMANENT Cancelled" {
		t.Errorf("notices %+v status %q", out.notices, out.get(m1.Event.ID))
	}
}

// 📤 and ❌ on anything but a waiting email are ordinary reactions: nothing
// is sent, cancelled or bridged.
func TestReactionOnNonWaitingEventDoesNothing(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	sent := matrixMsg(portal, "already gone")
	resp, _ := c.HandleMatrixMessage(ctx, sent)
	resp.DB.MXID = sent.Event.ID
	_ = c.Main.Bridge.DB.Message.Insert(ctx, resp.DB)
	c.Main.Config.SendDelaySeconds = 60
	waiting := matrixMsg(portal, "still waiting")
	_, _ = c.HandleMatrixMessage(ctx, waiting)
	for _, key := range []string{"📤", "❌"} {
		if err := react(t, c, userReaction(portal, sent.Event.ID, key)); err != nil {
			t.Errorf("%s on a sent message: %v", key, err)
		}
	}
	if err := react(t, c, userReaction(portal, waiting.Event.ID, "👍")); err != nil {
		t.Errorf("👍 on a waiting message: %v", err)
	}
	if len(fm.sent) != 1 || len(fm.updates) != 0 || len(out.notices) != 0 {
		t.Errorf("sent %d, updates %d, notices %d", len(fm.sent), len(fm.updates), len(out.notices))
	}
	if got := out.reactionsOn(waiting.Event.ID); !slices.Equal(got, controlKeys) || out.get(waiting.Event.ID) != "" {
		t.Errorf("the waiting email changed: reactions %v status %q", got, out.get(waiting.Event.ID))
	}
}

// The pending state event follows the timer and empties when the email
// leaves the queue: sent, cancelled or failed.
func TestPendingStateWrittenAndCleared(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	room := portal.MXID
	before := time.Now()
	m1, m2 := matrixMsg(portal, "one"), matrixMsg(portal, "two")
	_, _ = c.HandleMatrixMessage(ctx, m1)
	ps, n1 := lastPendingState(t, out, room)
	if ps.SendAt == nil || !slices.Equal(ps.Events, []id.EventID{m1.Event.ID}) {
		t.Fatalf("after one line %+v", ps)
	}
	if at := time.UnixMilli(*ps.SendAt); at.Before(before.Add(59*time.Second)) || at.After(time.Now().Add(61*time.Second)) {
		t.Errorf("send_at %v, want about a minute from now", at)
	}
	_, _ = c.HandleMatrixMessage(ctx, m2)
	ps, n2 := lastPendingState(t, out, room)
	if n2 <= n1 || !slices.Equal(ps.Events, []id.EventID{m1.Event.ID, m2.Event.ID}) {
		t.Errorf("after two lines %+v", ps)
	}
	target, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m1.Event.ID)
	_ = c.HandleMatrixEdit(ctx, &bridgev2.MatrixEdit{
		MatrixEventBase: bridgev2.MatrixEventBase[*event.MessageEventContent]{Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "uno"}, Portal: portal, Event: &event.Event{ID: "$edit"}},
		EditTarget:      target,
	})
	if _, n3 := lastPendingState(t, out, room); n3 <= n2 {
		t.Error("an edit restarts the timer but the state was not rewritten")
	}
	c.pending.sendNow(ctx, portal.PortalKey)
	if all := out.statesOf(room, "net.graysons.email.pending"); all[len(all)-1] != "{}" {
		t.Errorf("after send %s", all[len(all)-1])
	}

	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "three"))
	c.pending.cancel(ctx, portal.PortalKey)
	if all := out.statesOf(room, "net.graysons.email.pending"); all[len(all)-1] != "{}" {
		t.Errorf("after cancel %s", all[len(all)-1])
	}

	fm.sendErr = errors.New("smtp down")
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "four"))
	c.pending.sendNow(ctx, portal.PortalKey)
	if all := out.statesOf(room, "net.graysons.email.pending"); all[len(all)-1] != "{}" || out.pendingReactions() != 0 {
		t.Errorf("after a failed send: state %s, %d bot reactions", all[len(all)-1], out.pendingReactions())
	}
}

const wantCapabilities = `{"subject":2,"cooldown":2}`

func TestCapabilitiesPublishedOnce(t *testing.T) {
	ctx := context.Background()
	c, _, out, person := outgoingFixture(t)
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	group := testPortal(groupPortalID(people), &PortalMetadata{Kind: portalKindGroup, People: people})
	group.MXID = "!group:example.org"
	for i := 0; i < 2; i++ {
		c.publishRoomState(ctx, person)
		c.publishRoomState(ctx, group)
	}
	for _, room := range []id.RoomID{person.MXID, group.MXID} {
		if got := out.statesOf(room, "net.graysons.email.capabilities"); len(got) != 1 || got[0] != wantCapabilities {
			t.Errorf("%s capabilities %v, want one %s", room, got, wantCapabilities)
		}
	}
}

// Rooms made before the capabilities event existed get it at connect.
func TestCapabilitiesPublishedAtConnect(t *testing.T) {
	ctx := context.Background()
	c, _, out, person := outgoingFixture(t)
	// The bridge hands out one live portal per room, as bridgev2's cache does.
	live := map[networkid.PortalKey]*bridgev2.Portal{}
	c.existingPortalFunc = func(_ context.Context, row *database.Portal) *bridgev2.Portal {
		if live[row.PortalKey] == nil {
			live[row.PortalKey] = &bridgev2.Portal{Portal: row}
		}
		return live[row.PortalKey]
	}
	c.sweepRoomState(ctx)
	c.sweepRoomState(ctx)
	if got := out.statesOf(person.MXID, "net.graysons.email.capabilities"); len(got) != 1 || got[0] != wantCapabilities {
		t.Errorf("capabilities at connect %v, want one %s", got, wantCapabilities)
	}
}

// After a restart the waiting email gets a fresh set of reactions on its
// newest line, the old ones (including a single ⏳ from a row saved before
// the controls) are removed, and the pending state is written again.
func TestRestoredWaitingMessagesGetControls(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := outgoingFixture(t)
	m1, m2 := matrixMsg(portal, "before"), matrixMsg(portal, "the restart")
	m2.Event.Timestamp++
	_, _ = c.HandleMatrixMessage(ctx, m1)
	_, _ = c.HandleMatrixMessage(ctx, m2)
	// A row saved by an earlier version holds one ⏳ id of its own.
	row1, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, m1.Event.ID)
	legacy := out.react(ctx, portal.MXID, m1.Event.ID, "⏳")
	row1.Metadata.(*MessageMetadata).Pending.Reaction = legacy
	if err := c.Main.Bridge.DB.Message.Update(ctx, row1); err != nil {
		t.Fatal(err)
	}
	c.pending.stopTimers()
	old := out.reactionsOn(m2.Event.ID)
	stateCount := len(out.statesOf(portal.MXID, "net.graysons.email.pending"))

	c.pending.restore(ctx)
	if got := out.reactionsOn(m1.Event.ID); len(got) != 0 {
		t.Errorf("older line after restore %v", got)
	}
	if got := out.reactionsOn(m2.Event.ID); !slices.Equal(got, controlKeys) || out.pendingReactions() != 3 {
		t.Errorf("newest line after restore %v (had %v), %d in the room", got, old, out.pendingReactions())
	}
	if !slices.Contains(out.redacted, legacy) {
		t.Error("the earlier version's ⏳ was left behind")
	}
	ps, n := lastPendingState(t, out, portal.MXID)
	if n <= stateCount || !slices.Equal(ps.Events, []id.EventID{m1.Event.ID, m2.Event.ID}) {
		t.Errorf("pending state after restore %+v", ps)
	}
	if err := react(t, c, userReaction(portal, m2.Event.ID, "📤")); err != nil {
		t.Fatal(err)
	}
	if len(fm.sent) != 1 || out.pendingReactions() != 0 {
		t.Errorf("sent %d, %d bot reactions left", len(fm.sent), out.pendingReactions())
	}
}
