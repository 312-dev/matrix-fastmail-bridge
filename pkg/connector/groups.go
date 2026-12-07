// matrix-fastmail-bridge - A Matrix-email puppeting bridge for Fastmail.
// Copyright (C) 2026 Grayson Adams
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package connector

// Past group threads (ruling 9 with ruling 3's window). Live mail creates a
// group room when it arrives, but history only fills rooms that exist, so a
// person whose mail is mostly with others would have an empty room. At
// login and when the people with rooms change, the bridge reads each person
// room's newest backfill.initial_batch emails (within backfill.max_age),
// routes them exactly as live mail, and creates the group rooms they would
// have gone to, newest activity first, at most max_new_group_rooms per pass.
// A pass runs when the set of person rooms changes (see ensureRooms).
// bridgev2 then backfills each new room like any other.
//
// Every room a pass creates must get mail from that backfill. A thread is
// one room, as it is live: the room its newest email routes to, recorded
// before the rooms are backfilled, so a thread whose people changed (someone
// newly CC'd) does not also create a room for its earlier people that
// another room's backfill would empty. Mail already in a room is skipped,
// as backfill skips it.

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// routeProperties are the email properties routing reads.
var routeProperties = []string{
	"id", "threadId", "mailboxIds", "keywords", "receivedAt", "from", "to", "cc", "bcc",
	"header:List-Id:asText",
}

type foundGroup struct {
	people  []string
	latest  int64
	threads []string
}

func (c *EmailClient) discoverGroupRooms(ctx context.Context) error {
	cfg := c.Main.Config
	limit := cfg.MaxNewGroupRooms
	if !cfg.BridgeGroupThreads || limit <= 0 {
		return nil
	}
	portals, err := c.store.personPortals(ctx)
	if err != nil {
		return err
	}
	batch := cfg.Backfill.InitialBatch
	if batch <= 0 {
		batch = 50
	}
	var after *time.Time
	if maxAge := cfg.MaxAge(); maxAge > 0 {
		t := nowFunc().Add(-maxAge)
		after = &t
	}
	var emails []*jmap.Email
	seen := map[string]bool{}
	for _, portalID := range portals {
		if c.selfAddress(portalID) != "" {
			// Group threads hold someone else, whose own room finds them.
			continue
		}
		rows, err := c.store.addresses(ctx, portalID)
		if err != nil {
			return err
		}
		var addresses []string
		for _, r := range rows {
			addresses = append(addresses, r.Address)
		}
		res, err := c.API.QueryEmails(ctx, jmap.EmailQuery{
			Filter: c.backfillFilter(addresses, nil, after),
			Sort:   []jmap.Comparator{{Property: "receivedAt"}},
			Limit:  batch,
		})
		if err != nil {
			return err
		}
		page, err := c.fetchEmails(ctx, res.IDs, routeProperties, false)
		if err != nil {
			return err
		}
		for _, e := range page {
			if !seen[e.ID] {
				seen[e.ID] = true
				emails = append(emails, e)
			}
		}
	}
	// Newest first, the order backfill reads them in.
	slices.SortFunc(emails, func(a, b *jmap.Email) int {
		if d := b.ReceivedAt.Compare(a.ReceivedAt); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	found := map[string]*foundGroup{}
	threadTaken := map[string]bool{}
	for _, e := range emails {
		if e.ThreadID != "" && threadTaken[e.ThreadID] {
			continue
		}
		if in, err := c.inRoom(ctx, e.ID); err != nil {
			return err
		} else if in {
			continue
		}
		r, err := c.routeEmail(ctx, e)
		if err != nil {
			return err
		}
		if r == nil || r.kind != portalKindGroup || !r.newPortal {
			continue
		}
		key := groupKey(r.people)
		g := found[key]
		if g == nil {
			g = &foundGroup{people: r.people}
			found[key] = g
		}
		g.latest = max(g.latest, e.ReceivedAt.UnixMilli())
		if e.ThreadID != "" {
			threadTaken[e.ThreadID] = true
			g.threads = append(g.threads, e.ThreadID)
		}
	}
	groups := make([]*foundGroup, 0, len(found))
	for _, g := range found {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b *foundGroup) int {
		if c := cmp.Compare(b.latest, a.latest); c != 0 {
			return c
		}
		return slices.Compare(a.people, b.people)
	})
	if len(groups) > limit {
		zerolog.Ctx(ctx).Info().Int("found", len(groups)).Int("limit", limit).Msg("More past group threads than max_new_group_rooms; the rest follow on later syncs")
		groups = groups[:limit]
	}
	var everyone []*person
	for _, g := range groups {
		everyone = append(everyone, c.peopleFromKeys(g.people)...)
	}
	c.syncGhosts(ctx, everyone)
	for _, g := range groups {
		portalID := groupPortalID(g.people)
		if err = c.store.putGroup(ctx, portalID, g.people); err != nil {
			return err
		}
		for _, thread := range g.threads {
			if err = c.store.putThread(ctx, thread, portalID); err != nil {
				return err
			}
		}
		zerolog.Ctx(ctx).Info().Str("portal_id", string(portalID)).Int("people", len(g.people)).Msg("Creating room for a past group thread")
		c.queue(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:           bridgev2.RemoteEventChatResync,
				PortalKey:      c.portalKey(portalID),
				CreatePortal:   true,
				PostHandleFunc: c.publishRoomState,
			},
			ChatInfo: c.groupChatInfo(g.people),
		})
	}
	return nil
}

// ensureRooms creates the rooms a sync calls for: VIPs' rooms, then the
// group rooms of past threads with anyone who has a room. Passes run one at
// a time, and discovery runs only when the set of person rooms differs from
// the last pass's (saved with the login), so the passes of one start (login,
// then the first contact sync) and every reconnect do not each spend
// max_new_group_rooms.
func (c *EmailClient) ensureRooms(ctx context.Context) error {
	c.roomsLock.Lock()
	defer c.roomsLock.Unlock()
	if err := c.ensureVIPRooms(ctx); err != nil {
		return err
	}
	portals, err := c.store.personPortals(ctx)
	if err != nil {
		return err
	}
	parts := make([]string, len(portals))
	for i, p := range portals {
		parts[i] = string(p)
	}
	scan := strings.Join(parts, "\n")
	if scan == c.meta().RoomScan {
		return nil
	}
	if err = c.discoverGroupRooms(ctx); err != nil {
		return err
	}
	c.meta().RoomScan = scan
	c.saveLogin(ctx)
	return nil
}

// currentKey is the person a stored person key names now. Keys are written
// when a room is made; a contact change can then give the address to
// another card (an owner-rule change, a new VIP, a card created for a
// bare address), and routing, which keys mail by the address's owner now,
// would no longer find the room. A card that still owns one of its
// addresses keeps its key; otherwise its first address's owner takes over.
func (c *EmailClient) currentKey(key string) string {
	if id, ok := strings.CutPrefix(key, portalPrefixCard); ok {
		card := c.dir.card(id)
		if card == nil {
			return key
		}
		p := fromCard(card)
		for _, a := range p.Emails {
			if c.dir.personFor(a, "").Key == key {
				return key
			}
		}
		if a := p.primary(); a != "" {
			return c.dir.personFor(a, "").Key
		}
		return key
	}
	if addr, ok := strings.CutPrefix(key, portalPrefixAddr); ok {
		return c.dir.personFor(addr, "").Key
	}
	return key
}

// currentPeople is a group's stored person keys as the directory names the
// people now, sorted, one key per person: each key becomes its address's
// owner (currentKey), so a key for a card that has since lost the address
// to another card and the key of that card collapse into one, and a card
// key whose card is gone from the directory, which no longer resolves to
// an address, is dropped. If every key would be dropped, keys are kept.
func (c *EmailClient) currentPeople(keys []string) []string {
	var now []string
	for _, key := range keys {
		if id, ok := strings.CutPrefix(key, portalPrefixCard); ok && c.dir.card(id) == nil {
			continue
		}
		if k := c.currentKey(key); !slices.Contains(now, k) {
			now = append(now, k)
		}
	}
	if len(now) == 0 {
		now = slices.Clone(keys)
	}
	slices.Sort(now)
	return now
}

// resyncGroups keeps group rooms in step with the contact cards. A room
// whose people's keys changed is re-recorded under the new set, so mail
// with the same people still finds it; and a room whose generated name
// (joinNames of its members) no longer matches gets the new one. A name
// set by hand, one the room shows that is not the last the bridge set, is
// left alone. It runs at connect and after each contact change, before
// group discovery.
func (c *EmailClient) resyncGroups(ctx context.Context) {
	if c.Main.Bridge == nil || c.Main.Bridge.DB == nil {
		return
	}
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to list group rooms to resync")
		return
	}
	for _, row := range rows {
		pm, ok := row.Metadata.(*PortalMetadata)
		if !ok || row.Receiver != c.UserLogin.ID || !(pm.Kind == portalKindGroup || isGroupPortal(row.ID)) {
			continue
		}
		people, err := c.store.groupPeople(ctx, row.ID)
		if err != nil || len(people) == 0 {
			people = pm.People
		}
		now := c.currentPeople(people)
		before := slices.Sorted(slices.Values(people))
		moved := !slices.Equal(before, now)
		if moved {
			if err = c.store.putGroup(ctx, row.ID, now); err != nil {
				zerolog.Ctx(ctx).Err(err).Str("portal_id", string(row.ID)).Msg("Failed to record the group's people")
				continue
			}
			zerolog.Ctx(ctx).Info().Str("portal_id", string(row.ID)).Strs("before", before).Strs("now", now).Msg("Group people moved to other contact cards")
		}
		info := c.groupInfoFor(ctx, c.loadedPortal(ctx, row), now)
		if !moved && (info.Name == nil || *info.Name == row.Name) {
			continue
		}
		c.queue(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventChatResync, PortalKey: row.PortalKey},
			ChatInfo:  info,
		})
	}
}

// groupInfoFor is groupChatInfo for a room that may exist, without the
// name when the room's name was set by hand.
func (c *EmailClient) groupInfoFor(ctx context.Context, portal *bridgev2.Portal, people []string) *bridgev2.ChatInfo {
	info := c.groupChatInfo(people)
	if portal != nil && c.nameSetByHand(ctx, portal) {
		info.Name = nil
	}
	return info
}

// nameSetByHand reports a room whose name is not the last one the bridge
// set (bridgev2 keeps that in portal.Name): someone renamed it in Matrix.
// A room whose name cannot be read counts as named by hand, so it is never
// overwritten by mistake.
func (c *EmailClient) nameSetByHand(ctx context.Context, portal *bridgev2.Portal) bool {
	if portal.MXID == "" || !portal.NameSet {
		return false
	}
	name, err := c.out.roomName(ctx, portal.MXID)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to read the room name; leaving it")
		return true
	}
	return name != portal.Name
}
