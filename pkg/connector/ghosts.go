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

// Ghost profiles and email ownership.
//
// bridgev2 updates a ghost's profile from each room's own event queue
// whenever a room's member list carries one, and its "unchanged?" check is
// not locked, so many rooms created at once each sent the same display name
// and Synapse failed the concurrent PUTs. The bridge therefore leaves
// profiles out of member lists and sets them itself, one ghost at a time,
// before queueing the rooms.

import (
	"context"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

// syncGhosts brings each person's ghost profile up to date, once per
// person, under the connector's ghost lock. bridgev2 skips the name and
// avatar when they are unchanged.
func (c *EmailClient) syncGhosts(ctx context.Context, people []*person) {
	done := map[string]bool{}
	for _, p := range people {
		addr := p.primary()
		if addr == "" || done[addr] {
			continue
		}
		done[addr] = true
		if c.syncGhostFunc != nil {
			c.syncGhostFunc(ctx, p)
			continue
		}
		if c.Main.Bridge == nil {
			continue
		}
		c.Main.ghostLock.Lock()
		ghost, err := c.Main.Bridge.GetGhostByID(ctx, makeUserID(addr))
		if err != nil || ghost == nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("address", addr).Msg("Failed to get ghost")
		} else {
			ghost.UpdateInfo(ctx, c.userInfoFor(p))
		}
		c.Main.ghostLock.Unlock()
	}
}

func (c *EmailClient) peopleFromKeys(keys []string) []*person {
	out := make([]*person, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.personFromKey(k))
	}
	return out
}

// claimEmail makes portal the email's one room, unless it is already in
// another (ruling 9: every email lands in exactly one room). Emails bridged
// before the email_room table existed are found in bridgev2's own table.
func (c *EmailClient) claimEmail(ctx context.Context, emailID string, portal networkid.PortalID) bool {
	if c.Main.Bridge != nil && c.Main.Bridge.DB != nil {
		row, err := c.Main.Bridge.DB.Message.GetFirstPartByID(ctx, c.UserLogin.ID, makeMessageID(emailID))
		if err == nil && row != nil && row.Room.ID != portal {
			return false
		}
	}
	ok, err := c.store.claimEmail(ctx, emailID, portal)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Str("email_id", emailID).Msg("Failed to record the email's room")
		return false
	}
	return ok
}
