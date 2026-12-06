package connector

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

type ghostSyncs struct {
	mu    sync.Mutex
	names map[string][]string // primary address -> names synced
}

func (g *ghostSyncs) get(addr string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.names[addr]...)
}

// ghostFixture is a client whose directory gives payton@example.net to the
// "Pea" card (the lowest id, no VIPs yet), with ghosts already named for
// Pea and for Steady and Same, and no ghost for Nobody.
func ghostFixture(t *testing.T) (*EmailClient, *fakeMail, *ghostSyncs) {
	t.Helper()
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(&jmap.Card{ID: "D-Pvb", UID: "uid-pea", Name: &jmap.CardName{Full: "Pea"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-Wew", UID: "uid-payton", Name: &jmap.CardName{Full: "Payton Example"}, Emails: map[string]jmap.CardEmail{"e": {Address: "payton@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-s", UID: "uid-steady", Name: &jmap.CardName{Full: "Steady"}, Emails: map[string]jmap.CardEmail{"e": {Address: "steady@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-x", UID: "uid-same", Name: &jmap.CardName{Full: "Same"}, Emails: map[string]jmap.CardEmail{"e": {Address: "same@example.net"}}})
	fm.addCard(&jmap.Card{ID: "D-n", UID: "uid-nobody", Name: &jmap.CardName{Full: "Nobody"}, Emails: map[string]jmap.CardEmail{"e": {Address: "nobody@example.net"}}})
	if err := c.loadCards(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := dbutil.NewWithDialect(":memory:", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	raw.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	db := database.New("fastmail", c.Main.GetDBMetaTypes(), raw)
	if err = db.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	c.Main.Bridge = &bridgev2.Bridge{DB: db}
	for addr, name := range map[string]string{"payton@example.net": "Pea", "steady@example.net": "Steady", "same@example.net": "Same"} {
		if err = db.Ghost.Insert(ctx, &database.Ghost{ID: makeUserID(addr), Name: name, NameSet: true, Metadata: &GhostMetadata{}}); err != nil {
			t.Fatal(err)
		}
	}
	capture(c)
	syncs := &ghostSyncs{names: map[string][]string{}}
	c.syncGhostFunc = func(ctx context.Context, p *person) {
		syncs.mu.Lock()
		syncs.names[p.primary()] = append(syncs.names[p.primary()], p.Name)
		syncs.mu.Unlock()
	}
	return c, fm, syncs
}

// A ghost whose card owner changed while the bridge was down (here the
// VIP group now names Payton's card; on the box it was a code fix) gets the
// new name on connect, without waiting for new mail from that person.
func TestConnectResyncsChangedGhosts(t *testing.T) {
	c, fm, syncs := ghostFixture(t)
	addVIPs(fm, "uid-payton")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c.Main.Bridge.BackgroundCtx = ctx
	c.Connect(ctx)
	t.Cleanup(c.Disconnect)
	waitFor(t, "payton's ghost to be resynced", func() bool { return len(syncs.get("payton@example.net")) > 0 })
	if got := syncs.get("payton@example.net"); len(got) != 1 || got[0] != "Payton Example" {
		t.Errorf("payton synced as %v, want [Payton Example]", got)
	}
}

// A contact change that moves an address to another card, or renames a
// card, reaches every ghost it changes, even with no person room to follow
// the card; unchanged ghosts and people without a ghost are left alone.
func TestCardChangeResyncsChangedGhosts(t *testing.T) {
	ctx := context.Background()
	c, fm, syncs := ghostFixture(t)
	addVIPs(fm, "uid-payton")
	fm.cards["D-s"].Name = &jmap.CardName{Full: "Steady Renamed"}
	fm.cardChgs["c0"] = &jmap.Changes{OldState: "c0", NewState: "c1", Created: []string{"D-1", "D-2"}, Updated: []string{"D-s"}}
	fm.cardState = "c1"
	if err := c.syncCards(ctx); err != nil {
		t.Fatal(err)
	}
	if got := syncs.get("payton@example.net"); len(got) != 1 || got[0] != "Payton Example" {
		t.Errorf("payton synced as %v, want [Payton Example]", got)
	}
	if got := syncs.get("steady@example.net"); len(got) != 1 || got[0] != "Steady Renamed" {
		t.Errorf("steady synced as %v, want [Steady Renamed]", got)
	}
	if got := syncs.get("same@example.net"); len(got) != 0 {
		t.Errorf("unchanged ghost synced as %v", got)
	}
	if got := syncs.get("nobody@example.net"); len(got) != 0 {
		t.Errorf("person without a ghost synced as %v; that would create one", got)
	}
}

// countingTransport answers every request with 404 and counts them.
type countingTransport struct {
	mu sync.Mutex
	n  int
}

func (ct *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ct.mu.Lock()
	ct.n++
	ct.mu.Unlock()
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func (ct *countingTransport) count() int {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.n
}

// A ghost whose avatar cannot be fetched (no Gravatar for the address) is
// not looked up again for every message it sent. Found live 2026-12-06:
// the backfill of a note-to-self room logged "Updating ghost info in
// IfNecessary call" for each note, about 0.2 s apiece.
func TestMissingAvatarNotRefetchedPerMessage(t *testing.T) {
	tb := newTestBridge(t, nil, func(ec *EmailConnector) { ec.Config.RemoteAvatarLookup = true })
	ct := &countingTransport{}
	tb.c.Main.http = &http.Client{Transport: ct}
	selfNotes(tb.mail.fakeMail, 5)

	resp := <-createDM(tb, "me@example.org")
	waitFor(t, "history to fill the room", func() bool { return len(tb.hs.messages(resp.DMRoomID)) == 5 })
	// Once, to mark the missing avatar as settled.
	if n := tb.logs.count("Updating ghost info in IfNecessary call"); n > 1 {
		t.Errorf("ghost info updated %d times for 5 notes", n)
	}
	if n := ct.count(); n > 1 {
		t.Errorf("Gravatar asked %d times for one address", n)
	}
}
