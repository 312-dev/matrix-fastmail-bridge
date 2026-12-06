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
//
// A profile is set when the person's room is made or they join a group
// room, and when a cardless sender's mail arrives. resyncGhosts sweeps the
// existing ghosts after the contact directory is loaded on connect and
// after each contact change, so a card renamed in Fastmail, or an address
// that moved to another card, reaches Matrix without waiting for new mail.
// Synapse carries a global display name change into the member event of
// every room the ghost is in.

import (
	"context"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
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

// resyncGhosts syncs the ghost of each person on a contact card whose
// name or avatar, as the directory resolves it now, differs from the
// ghost's. Only ghosts that already exist are considered, so no ghost is
// created for a contact the bridge has never put in a room.
func (c *EmailClient) resyncGhosts(ctx context.Context) {
	if c.Main.Bridge == nil || c.Main.Bridge.DB == nil {
		return
	}
	var stale []*person
	for _, p := range c.dir.search("") {
		addr := p.primary()
		// A card whose primary address another card owns has no ghost of
		// its own: that address's ghost belongs to the owner.
		if c.dir.personFor(addr, "").CardID != p.CardID {
			continue
		}
		// The ghost of one of the user's own addresses is named after the
		// identity (selfPerson), not after a card that lists the address.
		if c.isMine(addr) {
			continue
		}
		ghost, err := c.Main.Bridge.DB.Ghost.GetByID(ctx, makeUserID(addr))
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Str("address", addr).Msg("Failed to read ghost")
			continue
		}
		if ghost != nil && ghostDiffers(ghost, c.userInfoFor(p)) {
			stale = append(stale, p)
		}
	}
	if len(stale) > 0 {
		zerolog.Ctx(ctx).Info().Int("ghosts", len(stale)).Msg("Updating ghost profiles that differ from contact cards")
	}
	c.syncGhosts(ctx, stale)
}

// ghostDiffers reports whether info would change the ghost's name (the
// comparison bridgev2 makes) or its avatar id. An avatar that failed to
// download keeps its id, so a missing Gravatar is not fetched again on
// every pass.
func ghostDiffers(ghost *database.Ghost, info *bridgev2.UserInfo) bool {
	if info.Name != nil && (ghost.Name != *info.Name || !ghost.NameSet) {
		return true
	}
	return info.Avatar != nil && ghost.AvatarID != info.Avatar.ID
}

func (c *EmailClient) peopleFromKeys(keys []string) []*person {
	out := make([]*person, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.personFromKey(k))
	}
	return out
}

// inRoom reports an email already bridged into, or claimed for, a room.
func (c *EmailClient) inRoom(ctx context.Context, emailID string) (bool, error) {
	if c.Main.Bridge != nil && c.Main.Bridge.DB != nil {
		row, err := c.Main.Bridge.DB.Message.GetFirstPartByID(ctx, c.UserLogin.ID, makeMessageID(emailID))
		if err != nil {
			return false, err
		}
		if row != nil {
			return true, nil
		}
	}
	owner, err := c.store.emailRoom(ctx, emailID)
	return owner != "", err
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

// claimSelfCopy reports whether e is the copy of a note to self to bridge:
// the first copy seen of its Message-ID (see email_copy). Mail without a
// Message-ID is always bridged.
func (c *EmailClient) claimSelfCopy(ctx context.Context, e *jmap.Email) bool {
	if len(e.MessageID) == 0 || e.MessageID[0] == "" {
		return true
	}
	ok, err := c.store.claimCopy(ctx, e.MessageID[0], e.ID)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Str("email_id", e.ID).Msg("Failed to record the note to self's copy")
		return false
	}
	return ok
}
