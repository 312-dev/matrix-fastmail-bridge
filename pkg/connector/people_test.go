package connector

import (
	"context"
	"errors"
	"slices"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

func newTestClient(t *testing.T) (*EmailClient, *fakeMail) {
	t.Helper()
	fm := newFakeMail()
	ec := &EmailConnector{Config: Config{
		Backfill: BackfillConfig{InitialBatch: 50}, SendDelaySeconds: 60, PendingReaction: true,
		StripQuotes: true, StripSignatures: true, AttachOriginal: true, BridgeGroupThreads: true, MaxNewGroupRooms: 25,
		MinInlineImageKB: 10, SyncReadState: true, SyncFlagsAsPins: true, SyncDeletes: true,
		DefaultNotifications: NotificationsAll, SyncScope: SyncScopeVIPs, VIPGroup: "VIPs",
	}}
	ec.newMailAPI = func(string) MailAPI { return fm }
	login := &bridgev2.UserLogin{UserLogin: &database.UserLogin{ID: "u1", RemoteName: "me@example.org", Metadata: &UserLoginMetadata{Token: "tok", AccountID: "u1"}}}
	c := ec.newClient(login, fm)
	c.store = newTestStore(t)
	if err := c.refreshAccount(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, fm
}

func aliceCard() *jmap.Card {
	return &jmap.Card{
		ID:   "C1",
		Name: &jmap.CardName{Full: "Alice Example"},
		Emails: map[string]jmap.CardEmail{
			"e1": {Address: "Alice@Example.com", Pref: 1},
			"e2": {Address: "alice@work.example.org", Pref: 2},
		},
		Phones: map[string]jmap.CardPhone{"p1": {Number: "+1 (555) 010-0001"}},
		Media:  map[string]jmap.CardMedia{"m1": {Kind: "photo", URI: "data:image/png;base64,iVBORw0KGgo="}},
	}
}

func TestPersonFromCard(t *testing.T) {
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	if err := c.loadCards(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := c.dir.personFor("ALICE@work.example.org", "A. Example (Work)")
	if p.CardID != "C1" || p.Key != "card:C1" {
		t.Fatalf("person %+v", p)
	}
	if c.ghostIDFor("alice@work.example.org") != "mailto:alice@example.com" {
		t.Errorf("ghost must be named after the card's primary address, got %q", c.ghostIDFor("alice@work.example.org"))
	}
	info := c.userInfoFor(p)
	if *info.Name != "Alice Example" {
		t.Errorf("card name wins over From name: %q", *info.Name)
	}
	want := []string{"mailto:alice@example.com", "mailto:alice@work.example.org", "tel:+15550100001"}
	if !slices.Equal(info.Identifiers, want) {
		t.Errorf("identifiers %v, want %v", info.Identifiers, want)
	}
	if info.Avatar == nil || info.Avatar.Remove {
		t.Fatal("card photo not used")
	}
	data, err := info.Avatar.Get(context.Background())
	if err != nil || len(data) == 0 {
		t.Errorf("photo bytes %v %v", data, err)
	}
	if c.ghostIDFor("someone@example.net") != "mailto:someone@example.net" {
		t.Error("bare address ghost")
	}
}

func TestPersonWithoutCardNames(t *testing.T) {
	c, _ := newTestClient(t)
	p := c.dir.personFor("bob@example.net", "Bob Builder")
	info := c.userInfoFor(p)
	if *info.Name != "Bob Builder" {
		t.Errorf("From display name: %q", *info.Name)
	}
	if info.Avatar != nil {
		t.Error("no outside avatar lookups by default")
	}
	p = c.dir.personFor("bob@example.net", "")
	if *c.userInfoFor(p).Name != "bob@example.net" {
		t.Errorf("address fallback: %q", *c.userInfoFor(p).Name)
	}
	c.Main.Config.RemoteAvatarLookup = true
	if c.userInfoFor(p).Avatar == nil {
		t.Error("remote_avatar_lookup on: expected a Gravatar avatar")
	}
}

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"+1 (555) 010-0001":    "tel:+15550100001",
		"555-0100":             "tel:5550100",
		"tel:+44 20 7946 0000": "tel:+442079460000",
		"call me":              "",
	} {
		if got := telURI(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestContactListAndSearch(t *testing.T) {
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	fm.addCard(&jmap.Card{ID: "C2", Name: &jmap.CardName{Full: "Bob Builder"}, Emails: map[string]jmap.CardEmail{"x": {Address: "bob@example.net"}}})
	fm.addCard(&jmap.Card{ID: "C3", Name: &jmap.CardName{Full: "No Email"}, Phones: map[string]jmap.CardPhone{"p": {Number: "+15550100003"}}})
	_ = c.loadCards(context.Background())

	people := c.dir.search("")
	if len(people) != 2 {
		t.Fatalf("cards without email are not email contacts: %+v", people)
	}
	for q, want := range map[string]string{"alice": "C1", "WORK.example": "C1", "builder": "C2", "5550100001": "C1", "zzz": ""} {
		got := ""
		for _, p := range c.dir.search(q) {
			got += p.CardID
		}
		if got != want {
			t.Errorf("search %q: got %q want %q", q, got, want)
		}
	}
}

func TestResolvePersonAndRecordAddresses(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(ctx)

	for _, ident := range []string{"alice@work.example.org", "mailto:Alice@example.com", "tel:+1 555 010 0001", "+15550100001"} {
		p, err := c.resolvePerson(ident)
		if err != nil || p.CardID != "C1" {
			t.Errorf("%q: %+v %v", ident, p, err)
		}
	}
	if _, err := c.resolvePerson("tel:+15550100999"); !errors.Is(err, errUnknownPerson) {
		t.Errorf("unknown phone: %v", err)
	}
	if _, err := c.resolvePerson("not an address"); !errors.Is(err, errBadIdentifier) {
		t.Errorf("junk: %v", err)
	}
	if _, err := c.resolvePerson("me@example.org"); !errors.Is(err, errOwnAddress) {
		t.Errorf("own address: %v", err)
	}

	p, _ := c.resolvePerson("alice@example.com")
	portalID, meta, err := c.preparePersonPortal(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if portalID != "card:C1" || meta.Kind != portalKindPerson || meta.CardID != "C1" {
		t.Errorf("portal %q %+v", portalID, meta)
	}
	rows, _ := c.store.addresses(ctx, portalID)
	if len(rows) != 2 || rows[0].Source != sourceCard {
		t.Errorf("card addresses not recorded: %+v", rows)
	}
	again, _, _ := c.preparePersonPortal(ctx, c.dir.personFor("alice@work.example.org", ""))
	if again != portalID {
		t.Errorf("second start found %q", again)
	}

	bare, _ := c.resolvePerson("Carol <carol@example.net>")
	bareID, bareMeta, _ := c.preparePersonPortal(ctx, bare)
	if bareID != "mailto:carol@example.net" || bareMeta.CardID != "" {
		t.Errorf("bare portal %q %+v", bareID, bareMeta)
	}
	rows, _ = c.store.addresses(ctx, bareID)
	if len(rows) != 1 || rows[0].Source != sourceSeen {
		t.Errorf("bare address rows %+v", rows)
	}
}

func TestCardEditsMoveAddresses(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(ctx)
	p, _ := c.resolvePerson("alice@example.com")
	portalID, meta, _ := c.preparePersonPortal(ctx, p)

	// Edited in Fastmail: work address removed, a new one added.
	card := aliceCard()
	delete(card.Emails, "e2")
	card.Emails["e3"] = jmap.CardEmail{Address: "alice@home.example.net"}
	changed, err := c.applyCardToPortal(ctx, portalID, meta, card)
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	var got []string
	rows, _ := c.store.addresses(ctx, portalID)
	for _, r := range rows {
		got = append(got, r.Address+"/"+r.Source)
	}
	if !slices.Equal(got, []string{"alice@example.com/card", "alice@home.example.net/card"}) {
		t.Errorf("rows %v", got)
	}
	if changed, _ = c.applyCardToPortal(ctx, portalID, meta, card); changed {
		t.Error("no-op card update reported a change")
	}
	// Card deleted: the room keeps the addresses as seen.
	changed, _ = c.applyCardToPortal(ctx, portalID, meta, nil)
	rows, _ = c.store.addresses(ctx, portalID)
	if !changed || meta.CardID != "" || rows[0].Source != sourceSeen {
		t.Errorf("after delete: %v %+v %+v", changed, meta, rows)
	}
}

func TestAddAndRemoveAddressWritesCard(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(ctx)
	p, _ := c.resolvePerson("alice@example.com")
	portalID, meta, _ := c.preparePersonPortal(ctx, p)

	if err := c.addTheirAddress(ctx, portalID, meta, "Alice.New@example.net"); err != nil {
		t.Fatal(err)
	}
	if len(fm.cardUpdates["C1"]) != 1 {
		t.Fatalf("card not written: %v", fm.cardUpdates)
	}
	if fm.cards["C1"].EmailKey("alice.new@example.net") == "" {
		t.Error("address missing on card")
	}
	if r, _ := c.store.portalForAddress(ctx, "alice.new@example.net"); r != portalID {
		t.Errorf("not in room: %q", r)
	}
	if err := c.addTheirAddress(ctx, portalID, meta, "alice.new@example.net"); !errors.Is(err, errAlreadyPresent) {
		t.Errorf("duplicate add: %v", err)
	}
	if err := c.removeTheirAddress(ctx, portalID, meta, "alice@work.example.org"); err != nil {
		t.Fatal(err)
	}
	if fm.cards["C1"].EmailKey("alice@work.example.org") != "" {
		t.Error("removed address still on card")
	}

	// A bare address room gets a card on its first add.
	bare, _ := c.resolvePerson("dave@example.net")
	bareID, bareMeta, _ := c.preparePersonPortal(ctx, bare)
	if err := c.addTheirAddress(ctx, bareID, bareMeta, "dave@work.example.net"); err != nil {
		t.Fatal(err)
	}
	if len(fm.cardCreates) != 1 || !slices.Equal(fm.cardCreates[0][1:], []string{"dave@example.net", "dave@work.example.net"}) {
		t.Errorf("card create %v", fm.cardCreates)
	}
	if bareMeta.CardID == "" {
		t.Error("room not linked to the new card")
	}
	rows, _ := c.store.addresses(ctx, bareID)
	if len(rows) != 2 || rows[0].Source != sourceCard || rows[1].Source != sourceAdded {
		t.Errorf("rows after card create %+v", rows)
	}

	if err := c.removeTheirAddress(ctx, bareID, bareMeta, "dave@example.net"); err != nil {
		t.Fatal(err)
	}
	if err := c.removeTheirAddress(ctx, bareID, bareMeta, "dave@work.example.net"); !errors.Is(err, errLastAddress) {
		t.Errorf("removing the last address: %v", err)
	}
	if err := c.addTheirAddress(ctx, bareID, bareMeta, "alice@example.com"); !errors.Is(err, errAddressTaken) {
		t.Errorf("address of another room: %v", err)
	}
	if err := c.addTheirAddress(ctx, bareID, bareMeta, "me@example.org"); !errors.Is(err, errOwnAddress) {
		t.Errorf("own address: %v", err)
	}
}

var _ = networkid.PortalID("")
