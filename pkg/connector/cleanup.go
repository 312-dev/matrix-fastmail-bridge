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

// One-time tidy for rooms created before rooms waited for content (design
// ruling 2, "no empty rooms"): group rooms whose mail was routed elsewhere
// and VIP rooms made at login. Run by hand with the clean-empty-rooms
// command; it lists by default and deletes only with --apply.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/id"
)

// cleanEmptyRooms finds this login's rooms that hold no event except state
// (no message, reaction or redaction), asking the homeserver rather than
// the bridge's message table, and deletes them when apply is set. It
// returns a report for the command's reply.
func (c *EmailClient) cleanEmptyRooms(ctx context.Context, apply bool) string {
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		return fmt.Sprintf("Failed to list rooms: %v", err)
	}
	slices.SortFunc(rows, func(a, b *database.Portal) int { return strings.Compare(string(a.MXID), string(b.MXID)) })
	var empty []*database.Portal
	var lines, unchecked []string
	label := func(p *database.Portal) string {
		if p.Name == "" {
			return string(p.MXID)
		}
		return fmt.Sprintf("%s (%s)", p.MXID, p.Name)
	}
	for _, p := range rows {
		if p.Receiver != c.UserLogin.ID {
			continue
		}
		has, err := c.out.roomHasContent(ctx, p.MXID)
		if err != nil {
			unchecked = append(unchecked, fmt.Sprintf("%s: not checked (%v)", label(p), err))
			continue
		}
		if !has {
			empty = append(empty, p)
			lines = append(lines, label(p))
		}
	}
	var b strings.Builder
	switch {
	case len(empty) == 0:
		b.WriteString("No empty rooms.")
	case apply:
		c.out.deletePortals(ctx, empty)
		fmt.Fprintf(&b, "Deleted %d empty room(s):\n%s", len(empty), strings.Join(lines, "\n"))
	default:
		fmt.Fprintf(&b, "%d room(s) hold nothing but state:\n%s\n\nRun again with --apply to delete them.", len(empty), strings.Join(lines, "\n"))
	}
	if len(unchecked) > 0 {
		fmt.Fprintf(&b, "\n\nKept, could not be checked:\n%s", strings.Join(unchecked, "\n"))
	}
	return b.String()
}

// roomHasContent pages back through a room's timeline as the bridge bot
// and reports whether any event in it is not a state event.
func (o bridgeOutbox) roomHasContent(ctx context.Context, roomID id.RoomID) (bool, error) {
	conn, ok := o.br().Matrix.(*matrix.Connector)
	if !ok {
		return false, fmt.Errorf("not connected to a homeserver")
	}
	from := ""
	for range 50 {
		resp, err := conn.Bot.Messages(ctx, roomID, from, "", mautrix.DirectionBackward, nil, 100)
		if err != nil {
			return false, err
		}
		for _, evt := range resp.Chunk {
			if evt.StateKey == nil {
				return true, nil
			}
		}
		if resp.End == "" || len(resp.Chunk) == 0 {
			return false, nil
		}
		from = resp.End
	}
	// 5000 state events and no message: too unusual to call empty.
	return true, nil
}

// deletePortals removes the portals and their Matrix rooms, as bridgev2's
// delete-portal command does.
func (o bridgeOutbox) deletePortals(ctx context.Context, rows []*database.Portal) {
	br := o.br()
	var portals []*bridgev2.Portal
	for _, row := range rows {
		if portal, err := br.GetExistingPortalByKey(ctx, row.PortalKey); err == nil && portal != nil {
			portals = append(portals, portal)
		}
	}
	bridgev2.DeleteManyPortals(ctx, portals, func(portal *bridgev2.Portal, deleted bool, err error) {
		br.Log.Err(err).Stringer("room_id", portal.MXID).Bool("portal_deleted", deleted).Msg("Failed to delete an empty room")
	})
}
