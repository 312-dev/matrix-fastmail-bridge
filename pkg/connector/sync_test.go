package connector

import (
	"context"
	"fmt"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// syncFixture has one incoming email from Bob bridged into his room.
func syncFixture(t *testing.T) (*EmailClient, *fakeMail, *fakeOutbox, *bridgev2.Portal, *eventLog, *jmap.Email) {
	c, fm, out, portal := outgoingFixture(t)
	l := capture(c)
	e := mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	fm.addEmail(e)
	saveIncoming(t, c, portal, e)
	return c, fm, out, portal, l, e
}

// Ruling 11: seen in Fastmail marks it read in Matrix; the flag pins it.
func TestFastmailSeenAndFlag(t *testing.T) {
	ctx := context.Background()
	c, _, out, portal, l, e := syncFixture(t)
	e.Keywords = map[string]bool{"$seen": true, "$flagged": true}
	if err := c.handleUpdated(ctx, []string{"E1", "unknown"}); err != nil {
		t.Fatal(err)
	}
	if len(l.events) != 1 {
		t.Fatalf("events %v", l.types())
	}
	r := l.events[0].(*simplevent.Receipt)
	if r.LastTarget != "E1" || !r.Sender.IsFromMe || r.PortalKey != portal.PortalKey {
		t.Errorf("receipt %+v", r)
	}
	if fmt.Sprint(out.pins) != "[$inE1=true]" {
		t.Errorf("pins %v", out.pins)
	}
	// The same state again changes nothing.
	l.events = nil
	_ = c.handleUpdated(ctx, []string{"E1"})
	if len(l.events) != 0 || len(out.pins) != 1 {
		t.Errorf("repeat: events %v pins %v", l.types(), out.pins)
	}
	e.Keywords = map[string]bool{"$seen": true}
	_ = c.handleUpdated(ctx, []string{"E1"})
	if fmt.Sprint(out.pins) != "[$inE1=true $inE1=false]" {
		t.Errorf("unflag: %v", out.pins)
	}
}

// Ruling 12: deleted or trashed in Fastmail is redacted in Matrix.
func TestFastmailDeletes(t *testing.T) {
	ctx := context.Background()
	c, _, _, _, l, e := syncFixture(t)
	e.MailboxIDs = map[string]bool{"trash": true}
	_ = c.handleUpdated(ctx, []string{"E1"})
	if len(l.events) != 1 || l.events[0].(*simplevent.MessageRemove).TargetMessage != "E1" {
		t.Fatalf("trash: %v", l.types())
	}
	l.events = nil
	_ = c.handleDestroyed(ctx, []string{"E1", "gone"})
	if len(l.events) != 1 || l.events[0].GetType() != bridgev2.RemoteEventMessageRemove {
		t.Errorf("destroyed: %v", l.types())
	}
	l.events = nil
	c.Main.Config.SyncDeletes = false
	_ = c.handleDestroyed(ctx, []string{"E1"})
	if len(l.events) != 0 {
		t.Error("sync_deletes off still redacts")
	}
}

func TestMatrixReadMarksSeen(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal, _, e := syncFixture(t)
	row, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, "$inE1")
	err := c.HandleMatrixReadReceipt(ctx, &bridgev2.MatrixReadReceipt{Portal: portal, ExactMessage: row, ReadUpTo: e.ReceivedAt, LastRead: e.ReceivedAt.Add(-1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(fm.updates) != 1 || fm.updates[0]["E1"]["keywords/$seen"] != true {
		t.Fatalf("updates %v", fm.updates)
	}
	_ = c.HandleMatrixReadReceipt(ctx, &bridgev2.MatrixReadReceipt{Portal: portal, ExactMessage: row, ReadUpTo: e.ReceivedAt})
	if len(fm.updates) != 1 {
		t.Error("already seen, patched again")
	}
}

func TestMatrixPinsFlag(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal, _, _ := syncFixture(t)
	if err := c.handlePinnedEvents(ctx, portal, nil, []id.EventID{"$inE1", "$notours"}); err != nil {
		t.Fatal(err)
	}
	if len(fm.updates) != 1 || fm.updates[0]["E1"]["keywords/$flagged"] != true {
		t.Fatalf("pin: %v", fm.updates)
	}
	_ = c.handlePinnedEvents(ctx, portal, []id.EventID{"$inE1"}, nil)
	if len(fm.updates) != 2 || fm.updates[1]["E1"]["keywords/$flagged"] != nil {
		t.Errorf("unpin: %v", fm.updates)
	}
	if _, ok := fm.updates[1]["E1"]["keywords/$flagged"]; !ok {
		t.Error("unpin must remove the keyword")
	}
}

// Matrix deletes move the email to Trash.
func TestMatrixDeleteTrashes(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal, _, _ := syncFixture(t)
	row, _ := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, "$inE1")
	if err := c.HandleMatrixMessageRemove(ctx, &bridgev2.MatrixMessageRemove{TargetMessage: row}); err != nil {
		t.Fatal(err)
	}
	_ = portal
	if len(fm.updates) != 1 || fmt.Sprint(fm.updates[0]["E1"]["mailboxIds"]) != "map[trash:true]" {
		t.Errorf("updates %v", fm.updates)
	}
}
