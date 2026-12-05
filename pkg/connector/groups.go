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
// have gone to, newest activity first, at most max_new_group_rooms per run.
// bridgev2 then backfills each new room like any other.

import (
	"cmp"
	"context"
	"slices"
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
	people []string
	latest int64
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
	found := map[string]*foundGroup{}
	for _, portalID := range portals {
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
		emails, err := c.fetchEmails(ctx, res.IDs, routeProperties, false)
		if err != nil {
			return err
		}
		for _, e := range emails {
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
	for _, g := range groups {
		portalID := groupPortalID(g.people)
		if err = c.store.putGroup(ctx, portalID, g.people); err != nil {
			return err
		}
		zerolog.Ctx(ctx).Info().Str("portal_id", string(portalID)).Int("people", len(g.people)).Msg("Creating room for a past group thread")
		c.queue(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:           bridgev2.RemoteEventChatResync,
				PortalKey:      c.portalKey(portalID),
				CreatePortal:   true,
				PostHandleFunc: c.publishIdentifiers,
			},
			ChatInfo: c.groupChatInfo(g.people),
		})
	}
	return nil
}

// ensureRooms creates the rooms a sync calls for: VIPs' rooms, then the
// group rooms of past threads with anyone who has a room.
func (c *EmailClient) ensureRooms(ctx context.Context) error {
	if err := c.ensureVIPRooms(ctx); err != nil {
		return err
	}
	return c.discoverGroupRooms(ctx)
}
