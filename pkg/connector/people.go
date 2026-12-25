package connector

// People (rulings 1, 1a, 13, 15). A person is a Fastmail contact card, or
// one bare address when there is no card. The card is the source of truth
// for which addresses belong to someone: its addresses fold into their one
// room, edits to the card anywhere move addresses in or out of the room, and
// addresses added through the bridge are written to the card.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

var (
	errUnknownPerson  = errors.New("no contact card has that phone number")
	errBadIdentifier  = errors.New("not an email address or phone number")
	errOwnAddress     = errors.New("that is one of your own addresses")
	errAlreadyPresent = errors.New("that address is already in this chat")
	errLastAddress    = errors.New("a chat needs at least one address")
	errNotInChat      = errors.New("that address is not in this chat")
)

type person struct {
	// Key is personKey: "card:<id>" or "mailto:<address>".
	Key    string
	CardID string
	// Emails are normalized, most preferred first.
	Emails []string
	Phones []string
	// Name is the card's name, else the display name the mail came with,
	// trimmed; "" when neither has one.
	Name string
	card *jmap.Card
}

func (p *person) primary() string {
	if len(p.Emails) == 0 {
		return ""
	}
	return p.Emails[0]
}

// directory caches the account's contact cards, indexed by address and
// phone number.
type directory struct {
	lock      sync.RWMutex
	cards     map[string]*jmap.Card
	byAddress map[string]string
	byPhone   map[string]string
	// vipGroup is the group card whose members win a shared address.
	vipGroup string
}

func newDirectory(vipGroup string) *directory {
	return &directory{cards: map[string]*jmap.Card{}, byAddress: map[string]string{}, byPhone: map[string]string{}, vipGroup: vipGroup}
}

func (d *directory) replace(cards []jmap.Card) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.cards = map[string]*jmap.Card{}
	for i := range cards {
		d.cards[cards[i].ID] = &cards[i]
	}
	d.indexLocked()
}

// update applies changed and destroyed cards.
func (d *directory) update(changed []jmap.Card, destroyed []string) {
	d.lock.Lock()
	defer d.lock.Unlock()
	for _, id := range destroyed {
		delete(d.cards, id)
	}
	for i := range changed {
		d.cards[changed[i].ID] = &changed[i]
	}
	d.indexLocked()
}

// indexLocked maps each address and number to one card. Fastmail can hold
// the same address on two cards (an "Autosaved" card beside the one the
// user keeps), and the owner decides the person key, so the room, the
// group key and the ghost's name: a VIP card wins, then the lowest card id.
// The order never depends on map iteration.
func (d *directory) indexLocked() {
	vips := map[string]bool{}
	for _, c := range d.cards {
		if strings.EqualFold(c.Kind, "group") && d.vipGroup != "" && c.FullName() == d.vipGroup {
			for uid, in := range c.Members {
				if in {
					vips[bareUID(uid)] = true
				}
			}
		}
	}
	all := make([]*jmap.Card, 0, len(d.cards))
	for _, c := range d.cards {
		all = append(all, c)
	}
	slices.SortFunc(all, func(a, b *jmap.Card) int {
		av, bv := a.UID != "" && vips[bareUID(a.UID)], b.UID != "" && vips[bareUID(b.UID)]
		if av != bv {
			if av {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	d.byAddress = map[string]string{}
	d.byPhone = map[string]string{}
	for _, card := range all {
		for _, a := range card.EmailAddresses() {
			if n := normalizeAddress(a); n != "" {
				if _, taken := d.byAddress[n]; !taken {
					d.byAddress[n] = card.ID
				}
			}
		}
		for _, p := range card.PhoneNumbers() {
			if t := telURI(p); t != "" {
				if _, taken := d.byPhone[t]; !taken {
					d.byPhone[t] = card.ID
				}
			}
		}
	}
}

func (d *directory) card(id string) *jmap.Card {
	d.lock.RLock()
	defer d.lock.RUnlock()
	return d.cards[id]
}

func fromCard(card *jmap.Card) *person {
	p := &person{Key: personKey(card.ID, ""), CardID: card.ID, Name: strings.TrimSpace(card.FullName()), card: card}
	for _, a := range card.EmailAddresses() {
		if n := normalizeAddress(a); n != "" && !containsString(p.Emails, n) {
			p.Emails = append(p.Emails, n)
		}
	}
	for _, ph := range card.PhoneNumbers() {
		if t := telURI(ph); t != "" && !containsString(p.Phones, t) {
			p.Phones = append(p.Phones, t)
		}
	}
	return p
}

// personFor is whoever address belongs to. displayName is the name the mail
// came with, used when there is no card or the card has no name.
func (d *directory) personFor(address, displayName string) *person {
	address = normalizeAddress(address)
	displayName = strings.TrimSpace(displayName)
	d.lock.RLock()
	card := d.cards[d.byAddress[address]]
	d.lock.RUnlock()
	if card != nil {
		p := fromCard(card)
		if p.Name == "" {
			p.Name = displayName
		}
		return p
	}
	return &person{Key: personKey("", address), Emails: []string{address}, Name: displayName}
}

func (d *directory) personForPhone(tel string) *person {
	d.lock.RLock()
	card := d.cards[d.byPhone[tel]]
	d.lock.RUnlock()
	if card == nil {
		return nil
	}
	return fromCard(card)
}

// vips lists the people with an address on the cards that are members of
// the group card named groupName. Fastmail keeps VIPs that way: a group
// card whose members are keyed by the member cards' uid, with or without
// a urn:uuid: prefix.
func (d *directory) vips(groupName string) []*person {
	d.lock.RLock()
	defer d.lock.RUnlock()
	members := map[string]bool{}
	for _, c := range d.cards {
		if strings.EqualFold(c.Kind, "group") && c.FullName() == groupName {
			for uid, in := range c.Members {
				if in {
					members[bareUID(uid)] = true
				}
			}
		}
	}
	var out []*person
	for _, c := range d.cards {
		if strings.EqualFold(c.Kind, "group") || c.UID == "" || !members[bareUID(c.UID)] {
			continue
		}
		if p := fromCard(c); len(p.Emails) > 0 {
			out = append(out, p)
		}
	}
	sortPeople(out)
	return out
}

func bareUID(uid string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(uid), "urn:uuid:"))
}

// search lists the people on cards with at least one address whose name,
// addresses or phone numbers contain query (case-insensitive). An empty
// query lists them all.
func (d *directory) search(query string) []*person {
	query = strings.ToLower(strings.TrimSpace(query))
	digits := onlyDigits(query)
	d.lock.RLock()
	cards := make([]*jmap.Card, 0, len(d.cards))
	for _, c := range d.cards {
		cards = append(cards, c)
	}
	d.lock.RUnlock()
	var out []*person
	for _, card := range cards {
		p := fromCard(card)
		if len(p.Emails) == 0 || strings.EqualFold(card.Kind, "group") {
			continue
		}
		if query == "" || strings.Contains(strings.ToLower(p.Name), query) || matchesAny(p.Emails, query) ||
			(len(digits) >= 3 && matchesAny(p.Phones, digits)) {
			out = append(out, p)
		}
	}
	sortPeople(out)
	return out
}

func looksLikePhone(s string) bool {
	s = strings.TrimPrefix(strings.TrimSpace(s), "tel:")
	return strings.Trim(s, "+0123456789 -().") == "" && onlyDigits(s) != ""
}

func sortPeople(people []*person) {
	sort.Slice(people, func(i, j int) bool {
		a, b := strings.ToLower(people[i].Name), strings.ToLower(people[j].Name)
		if a != b {
			return a < b
		}
		return people[i].primary() < people[j].primary()
	})
}

func matchesAny(list []string, q string) bool {
	for _, s := range list {
		if strings.Contains(s, q) {
			return true
		}
	}
	return false
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// telURI turns a phone number as written on a card into a tel: URI: a leading
// + is kept and everything but digits dropped. Without a + the number stays
// local; the bridge does not guess a country.
func telURI(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "tel:"))
	digits := onlyDigits(s)
	if len(digits) < 3 {
		return ""
	}
	if strings.HasPrefix(s, "+") {
		return "tel:+" + digits
	}
	return "tel:" + digits
}

// loadCards replaces the directory with every card on the account and
// records the state for later ContactCard/changes calls.
func (c *EmailClient) loadCards(ctx context.Context) error {
	cards, state, err := c.API.GetCards(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to fetch contact cards: %w", err)
	}
	c.dir.replace(cards)
	c.meta().CardState = state
	return nil
}

// ghostIDFor names the ghost for whoever address belongs to: their card's
// primary address, else the address itself.
func (c *EmailClient) ghostIDFor(address string) networkid.UserID {
	return makeUserID(c.dir.personFor(address, "").primary())
}

func (c *EmailClient) userInfoFor(p *person) *bridgev2.UserInfo {
	name := p.Name
	if name == "" {
		name = p.primary()
	}
	info := &bridgev2.UserInfo{
		Name:  ptr.Ptr(name),
		IsBot: ptr.Ptr(false),
	}
	for _, e := range p.Emails {
		info.Identifiers = append(info.Identifiers, mailtoURI(e))
	}
	info.Identifiers = append(info.Identifiers, p.Phones...)
	if p.card != nil {
		info.Avatar = c.cardAvatar(p.card)
	}
	if info.Avatar == nil && c.Main.Config.RemoteAvatarLookup && p.primary() != "" {
		info.Avatar = c.gravatar(p.primary())
	}
	cardID := p.CardID
	info.ExtraUpdates = func(ctx context.Context, ghost *bridgev2.Ghost) bool {
		meta := ghost.Metadata.(*GhostMetadata)
		if meta.CardID != cardID {
			meta.CardID = cardID
			return true
		}
		return false
	}
	return info
}

// cardAvatar is the card's photo: a blob on the account, a data: URI, or a
// web URL. A card without one gets no avatar, so clients show initials.
func (c *EmailClient) cardAvatar(card *jmap.Card) *bridgev2.Avatar {
	if blobID, mediaType := card.PhotoBlob(); blobID != "" {
		return &bridgev2.Avatar{
			ID: networkid.AvatarID("blob:" + blobID),
			Get: func(ctx context.Context) ([]byte, error) {
				return c.API.Download(ctx, blobID, mediaType, "photo")
			},
		}
	}
	uri := card.PhotoURI()
	switch {
	case strings.HasPrefix(uri, "data:"):
		sum := sha256.Sum256([]byte(uri))
		return &bridgev2.Avatar{
			ID:  networkid.AvatarID("data:" + hex.EncodeToString(sum[:8])),
			Get: func(ctx context.Context) ([]byte, error) { return decodeDataURI(uri) },
		}
	case strings.HasPrefix(uri, "https://"):
		return &bridgev2.Avatar{
			ID:  networkid.AvatarID(uri),
			Get: func(ctx context.Context) ([]byte, error) { return c.Main.httpGet(ctx, uri) },
		}
	}
	return nil
}

func decodeDataURI(uri string) ([]byte, error) {
	meta, data, ok := strings.Cut(strings.TrimPrefix(uri, "data:"), ",")
	if !ok {
		return nil, errors.New("malformed data: URI")
	}
	if strings.HasSuffix(meta, ";base64") {
		return base64.StdEncoding.DecodeString(data)
	}
	return []byte(data), nil
}

// gravatar is the opt-in remote lookup (remote_avatar_lookup). Gravatar
// answers 404 for addresses without a picture, which leaves the ghost
// without an avatar.
func (c *EmailClient) gravatar(address string) *bridgev2.Avatar {
	sum := sha256.Sum256([]byte(normalizeAddress(address)))
	hash := hex.EncodeToString(sum[:])
	u := "https://www.gravatar.com/avatar/" + hash + "?d=404&s=512"
	return &bridgev2.Avatar{
		ID:  networkid.AvatarID("gravatar:" + hash),
		Get: func(ctx context.Context) ([]byte, error) { return c.Main.httpGet(ctx, u) },
	}
}

func (ec *EmailConnector) httpGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	client := ec.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, u)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
}

func (c *EmailClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	address := addressFromUserID(ghost.ID)
	if address == "" {
		return nil, fmt.Errorf("ghost id %q is not a mailto: address", ghost.ID)
	}
	if c.isMine(address) {
		return c.ghostInfo(ghost, c.selfPerson(address)), nil
	}
	return c.ghostInfo(ghost, c.dir.personFor(address, ghost.Name)), nil
}

// ghostInfo is userInfoFor(p) for an existing ghost, without an avatar the
// ghost already tried and failed to fetch (same id, nothing uploaded, as
// for an address with no Gravatar). bridgev2 asks for a ghost's info before
// each message it sends while the ghost's avatar is not set, and fetches
// the avatar again every time; without the avatar it marks it set, so one
// failed fetch is not repeated for every email. A new avatar id (a changed
// card photo) is fetched as usual.
func (c *EmailClient) ghostInfo(ghost *bridgev2.Ghost, p *person) *bridgev2.UserInfo {
	info := c.userInfoFor(p)
	if info.Avatar != nil && ghost != nil && ghost.AvatarID == info.Avatar.ID && ghost.AvatarMXC == "" {
		info.Avatar = nil
	}
	return info
}

// resolvePerson reads a start-chat identifier: an address (bare, mailto: or
// "Name <address>") or a phone number on one of the user's cards. One of the
// user's own addresses is the user (selfPerson), for a note-to-self chat.
func (c *EmailClient) resolvePerson(identifier string) (*person, error) {
	identifier = strings.TrimSpace(identifier)
	if address := normalizeAddress(identifier); address != "" {
		if c.isMine(address) {
			return c.selfPerson(address), nil
		}
		name := ""
		if i := strings.Index(identifier, "<"); i > 0 {
			name = strings.Trim(strings.TrimSpace(identifier[:i]), `"`)
		}
		return c.dir.personFor(address, name), nil
	}
	if tel := telURI(identifier); tel != "" && looksLikePhone(identifier) {
		if p := c.dir.personForPhone(tel); p != nil && len(p.Emails) > 0 {
			return p, nil
		}
		return nil, errUnknownPerson
	}
	return nil, errBadIdentifier
}

// selfPerson is the other party of a note-to-self chat: one of the user's
// own addresses, named after the identity that sends as it. It never has a
// card, even when the user keeps a contact card of their own.
func (c *EmailClient) selfPerson(address string) *person {
	address = normalizeAddress(address)
	name := ""
	if ident := identityFor(c.getIdentities(), address); ident != nil {
		name = strings.TrimSpace(ident.Name)
	}
	return &person{Key: personKey("", address), Emails: []string{address}, Name: name}
}

// isSelf reports a person who is one of the user's own addresses.
func (c *EmailClient) isSelf(p *person) bool {
	return p.CardID == "" && len(p.Emails) == 1 && c.isMine(p.Emails[0])
}

// selfAddress is the user's own address a note-to-self room is with, or ""
// for any other room. A note-to-self room is the bare-address room
// ("mailto:<address>") of one of the user's own addresses.
func (c *EmailClient) selfAddress(portalID networkid.PortalID) string {
	if a := addressFromUserID(networkid.UserID(portalID)); a != "" && c.isMine(a) {
		return a
	}
	return ""
}

// existingPersonPortal is the room already holding any of p's addresses.
// The user's own addresses belong only to their note-to-self rooms, so they
// never find another person's room, even one whose card lists them.
func (c *EmailClient) existingPersonPortal(ctx context.Context, p *person) (networkid.PortalID, error) {
	if c.isSelf(p) {
		want := addrPortalID(p.primary())
		id, err := c.store.portalForAddress(ctx, p.primary())
		if err != nil || id != want {
			return "", err
		}
		return id, nil
	}
	for _, a := range p.Emails {
		if c.isMine(a) {
			continue
		}
		id, err := c.store.portalForAddress(ctx, a)
		if err != nil || id != "" {
			return id, err
		}
	}
	return "", nil
}

// preparePersonPortal finds or names p's room and records its addresses
// (ruling 1): every address on the card, or the one bare address. An
// address already in another person's room stays there.
func (c *EmailClient) preparePersonPortal(ctx context.Context, p *person) (networkid.PortalID, *PortalMetadata, error) {
	if c.isSelf(p) {
		return c.prepareSelfPortal(ctx, p.primary())
	}
	portalID, err := c.existingPersonPortal(ctx, p)
	if err != nil {
		return "", nil, err
	}
	if portalID == "" {
		if p.CardID != "" {
			portalID = cardPortalID(p.CardID)
		} else {
			portalID = addrPortalID(p.primary())
		}
	}
	meta := &PortalMetadata{Kind: portalKindPerson, CardID: p.CardID}
	source := sourceSeen
	if p.CardID != "" {
		source = sourceCard
	}
	for _, a := range p.Emails {
		if err = c.store.putAddress(ctx, portalID, a, source); err != nil && !errors.Is(err, errAddressTaken) {
			return "", nil, err
		}
	}
	return portalID, meta, nil
}

// prepareSelfPortal names the note-to-self room for one of the user's own
// addresses and records the address there. A row left for that address in
// another person's room (a card that lists it) moves here: mail is never
// routed to that room by the user's own address.
func (c *EmailClient) prepareSelfPortal(ctx context.Context, address string) (networkid.PortalID, *PortalMetadata, error) {
	portalID := addrPortalID(address)
	current, err := c.store.portalForAddress(ctx, address)
	if err != nil {
		return "", nil, err
	}
	if current != "" && current != portalID {
		if err = c.store.deleteAddress(ctx, current, address); err != nil {
			return "", nil, err
		}
	}
	if err = c.store.putAddress(ctx, portalID, address, sourceSeen); err != nil {
		return "", nil, err
	}
	return portalID, &PortalMetadata{Kind: portalKindPerson}, nil
}

// applyCardToPortal brings a person room's addresses in line with its card
// after an edit anywhere (ruling 1a). card nil means the card was deleted:
// the room keeps its addresses as seen ones. Reports whether anything moved.
func (c *EmailClient) applyCardToPortal(ctx context.Context, portalID networkid.PortalID, meta *PortalMetadata, card *jmap.Card) (bool, error) {
	rows, err := c.store.addresses(ctx, portalID)
	if err != nil {
		return false, err
	}
	changed := false
	if card == nil {
		for _, r := range rows {
			if r.Source != sourceSeen {
				if err = c.store.putAddress(ctx, portalID, r.Address, sourceSeen); err != nil {
					return changed, err
				}
				changed = true
			}
		}
		if meta.CardID != "" {
			meta.CardID = ""
			changed = true
		}
		return changed, nil
	}
	onCard := fromCard(card).Emails
	for _, r := range rows {
		inCard := containsString(onCard, r.Address)
		switch {
		case !inCard && r.Source != sourceSeen:
			if err = c.store.deleteAddress(ctx, portalID, r.Address); err != nil {
				return changed, err
			}
			changed = true
		case inCard && r.Source == sourceSeen:
			if err = c.store.putAddress(ctx, portalID, r.Address, sourceCard); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	for _, a := range onCard {
		if !containsAddressRow(rows, a) {
			err = c.store.putAddress(ctx, portalID, a, sourceCard)
			if errors.Is(err, errAddressTaken) {
				continue
			} else if err != nil {
				return changed, err
			}
			changed = true
		}
	}
	if meta.CardID != card.ID {
		meta.CardID = card.ID
		changed = true
	}
	return changed, nil
}

func containsAddressRow(rows []addressRow, address string) bool {
	for _, r := range rows {
		if r.Address == address {
			return true
		}
	}
	return false
}

// addTheirAddress adds an address to a person room and writes it to the
// card, creating a card from the room's addresses when there is none
// (ruling 1a).
func (c *EmailClient) addTheirAddress(ctx context.Context, portalID networkid.PortalID, meta *PortalMetadata, address string) error {
	address = normalizeAddress(address)
	if address == "" {
		return errBadIdentifier
	}
	if c.isMine(address) {
		return errOwnAddress
	}
	current, err := c.store.portalForAddress(ctx, address)
	if err != nil {
		return err
	} else if current == portalID {
		return errAlreadyPresent
	} else if current != "" {
		return errAddressTaken
	}
	rows, err := c.store.addresses(ctx, portalID)
	if err != nil {
		return err
	}
	if card := c.dir.card(meta.CardID); card != nil {
		if card.EmailKey(address) == "" {
			sum := sha256.Sum256([]byte(address))
			key := "bridge" + hex.EncodeToString(sum[:6])
			if err = c.API.UpdateCard(ctx, card.ID, jmap.PatchObject{
				"emails/" + key: map[string]any{"@type": "EmailAddress", "address": address},
			}); err != nil {
				return fmt.Errorf("failed to add the address to the contact card: %w", err)
			}
			updated := *card
			updated.Emails = map[string]jmap.CardEmail{key: {Address: address}}
			for k, v := range card.Emails {
				updated.Emails[k] = v
			}
			c.dir.update([]jmap.Card{updated}, nil)
		}
	} else {
		book, err := c.API.DefaultAddressBook(ctx)
		if err != nil {
			return err
		}
		var addresses []string
		for _, r := range rows {
			addresses = append(addresses, r.Address)
		}
		addresses = append(addresses, address)
		name := c.portalPersonName(ctx, portalID)
		cardID, err := c.API.CreateCard(ctx, book, name, addresses)
		if err != nil {
			return fmt.Errorf("failed to create a contact card: %w", err)
		}
		meta.CardID = cardID
		for _, r := range rows {
			if err = c.store.putAddress(ctx, portalID, r.Address, sourceCard); err != nil {
				return err
			}
		}
		if cards, _, err := c.API.GetCards(ctx, []string{cardID}); err == nil {
			c.dir.update(cards, nil)
		}
	}
	return c.store.putAddress(ctx, portalID, address, sourceAdded)
}

// removeTheirAddress takes an address out of a person room and off its card.
// The last address cannot be removed.
func (c *EmailClient) removeTheirAddress(ctx context.Context, portalID networkid.PortalID, meta *PortalMetadata, address string) error {
	address = normalizeAddress(address)
	rows, err := c.store.addresses(ctx, portalID)
	if err != nil {
		return err
	}
	if !containsAddressRow(rows, address) {
		return errNotInChat
	}
	if len(rows) == 1 {
		return errLastAddress
	}
	if card := c.dir.card(meta.CardID); card != nil {
		if key := card.EmailKey(address); key != "" {
			if err = c.API.UpdateCard(ctx, card.ID, jmap.PatchObject{"emails/" + key: nil}); err != nil {
				return fmt.Errorf("failed to remove the address from the contact card: %w", err)
			}
			updated := *card
			updated.Emails = map[string]jmap.CardEmail{}
			for k, v := range card.Emails {
				if k != key {
					updated.Emails[k] = v
				}
			}
			c.dir.update([]jmap.Card{updated}, nil)
		}
	}
	return c.store.deleteAddress(ctx, portalID, address)
}

// portalPersonName is the name of the person in a room without a card: the
// ghost's display name when the bridge has one, else "".
func (c *EmailClient) portalPersonName(ctx context.Context, portalID networkid.PortalID) string {
	if c.Main.Bridge == nil {
		return ""
	}
	portal, err := c.Main.Bridge.GetExistingPortalByKey(ctx, networkid.PortalKey{ID: portalID, Receiver: c.UserLogin.ID})
	if err != nil || portal == nil || portal.OtherUserID == "" {
		return ""
	}
	ghost, err := c.Main.Bridge.GetGhostByID(ctx, portal.OtherUserID)
	if err != nil || ghost == nil || ghost.Name == addressFromUserID(ghost.ID) {
		return ""
	}
	return ghost.Name
}

// hasOwnMail reports whether any of p's newest backfill.initial_batch
// emails (within backfill.max_age) would be backfilled into portalID, their
// person room.
func (c *EmailClient) hasOwnMail(ctx context.Context, p *person, portalID networkid.PortalID) (bool, error) {
	cfg := c.Main.Config
	batch := cfg.Backfill.InitialBatch
	if batch <= 0 {
		batch = 50
	}
	var after *time.Time
	if maxAge := cfg.MaxAge(); maxAge > 0 {
		t := nowFunc().Add(-maxAge)
		after = &t
	}
	res, err := c.API.QueryEmails(ctx, jmap.EmailQuery{
		Filter: c.backfillFilter(p.Emails, nil, after),
		Sort:   []jmap.Comparator{{Property: "receivedAt"}},
		Limit:  batch,
	})
	if err != nil {
		return false, err
	}
	emails, err := c.fetchEmails(ctx, res.IDs, routeProperties, false)
	if err != nil {
		return false, err
	}
	for _, e := range emails {
		r, err := c.routeHistory(ctx, e)
		if err != nil {
			return false, err
		}
		if r != nil && r.portalID == portalID {
			return true, nil
		}
	}
	return false, nil
}

// ensureVIPRooms starts every VIP not yet started (sync_scope vips): their
// addresses are recorded, so their mail and group threads are bridged, and
// their room is created and backfilled like one started from a client once
// some of their mail would land in it (hasOwnMail; otherwise their first
// such email creates it). Someone already started, VIP or not, is left
// alone, and leaving VIPs removes nothing.
func (c *EmailClient) ensureVIPRooms(ctx context.Context) error {
	if c.Main.Config.SyncScope != SyncScopeVIPs {
		return nil
	}
	for _, p := range c.dir.vips(c.Main.Config.VIPGroup) {
		if !c.hasOtherAddress(p) {
			// A card of the user's own addresses (such as a family alias
			// that is also a Fastmail identity): mail to it is mail to the
			// user, so a room would stay empty.
			continue
		}
		existing, err := c.existingPersonPortal(ctx, p)
		if err != nil {
			return err
		}
		if existing != "" {
			continue
		}
		portalID, meta, err := c.preparePersonPortal(ctx, p)
		if err != nil {
			return err
		}
		// The VIP is started from here on (their group threads are found and
		// their mail is bridged), but a room with nothing in it is not made:
		// when none of their recent mail lands in it, the first email that
		// does creates it (queueEmail).
		if has, err := c.hasOwnMail(ctx, p, portalID); err != nil {
			return err
		} else if !has {
			zerolog.Ctx(ctx).Debug().Str("portal_id", string(portalID)).Msg("VIP has no mail of their own yet, room waits for it")
			continue
		}
		zerolog.Ctx(ctx).Info().Str("portal_id", string(portalID)).Msg("Creating room for VIP")
		c.syncGhosts(ctx, []*person{p})
		c.queue(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:           bridgev2.RemoteEventChatResync,
				PortalKey:      c.portalKey(portalID),
				CreatePortal:   true,
				PostHandleFunc: c.publishRoomState,
			},
			ChatInfo: c.personChatInfo(p, meta.CardID),
		})
	}
	return nil
}

// hasOtherAddress reports whether a person has an address that is not one
// of the user's own identities.
func (c *EmailClient) hasOtherAddress(p *person) bool {
	for _, a := range p.Emails {
		if !c.isMine(a) {
			return true
		}
	}
	return false
}
