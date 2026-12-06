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

import (
	"context"
	"encoding/json"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
)

// generatedNameStateType marks a room whose name the bridge built from its
// members ("Alice, Bob and Carol", see joinNames) rather than one chosen on
// the network. Seam ranks a network-chosen name above a name the user gave
// a room, and a built one below; the iMessage bridge sets the same event.
var generatedNameStateType = event.Type{Type: "dev.macoun.group_name", Class: event.StateEventType}

var generatedNameContent = json.RawMessage(`{"generated":true}`)

// capabilitiesStateType tells clients which of the bridge's email features
// a room supports, each with the version of its contract: the subject key
// on a message (ruling 8) and the cooldown's controls and pending state
// event (ruling 5a). Every Fastmail room has the same content.
var capabilitiesStateType = event.Type{Type: "net.graysons.email.capabilities", Class: event.StateEventType}

var capabilitiesContent = json.RawMessage(`{"subject":2,"cooldown":2}`)

// publishRoomState sends the room state a portal carries besides what
// bridgev2 sends: its identifiers (publishIdentifiers), its send handles
// (publishHandles), its capabilities and, for a group, the generated-name
// marker. It runs when a room is created (from its first backfill call,
// FetchMessages) and after a room's events are handled.
func (c *EmailClient) publishRoomState(ctx context.Context, portal *bridgev2.Portal) {
	c.publishIdentifiers(ctx, portal)
	c.publishHandles(ctx, portal)
	c.publishCapabilities(ctx, portal)
	c.markGeneratedName(ctx, portal)
}

// publishCapabilities sends the capabilities state event unless the room
// already has this content.
func (c *EmailClient) publishCapabilities(ctx context.Context, portal *bridgev2.Portal) {
	if portal == nil || portal.MXID == "" {
		return
	}
	pm, ok := portal.Metadata.(*PortalMetadata)
	if !ok || pm.PublishedCapabilities == string(capabilitiesContent) {
		return
	}
	if err := c.out.state(ctx, portal.MXID, capabilitiesStateType, capabilitiesContent); err != nil {
		c.UserLogin.Log.Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to publish the room's capabilities")
		return
	}
	pm.PublishedCapabilities = string(capabilitiesContent)
	c.savePortal(ctx, portal)
}

// markGeneratedName sends the generated-name marker to a group room once.
// Person rooms are named after their contact, so they carry none.
func (c *EmailClient) markGeneratedName(ctx context.Context, portal *bridgev2.Portal) {
	if portal == nil || portal.MXID == "" {
		return
	}
	pm, ok := portal.Metadata.(*PortalMetadata)
	if !ok || pm.NameMarked || !(pm.Kind == portalKindGroup || isGroupPortal(portal.ID)) {
		return
	}
	if err := c.out.state(ctx, portal.MXID, generatedNameStateType, generatedNameContent); err != nil {
		c.UserLogin.Log.Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to mark the room's name as generated")
		return
	}
	pm.NameMarked = true
	c.savePortal(ctx, portal)
}

// sweepRoomState gives every room of this login the generated-name marker
// (groups) and the capabilities event, for rooms made before they existed.
// It runs at connect; each is skipped where the live portal's metadata
// says the room already has it.
func (c *EmailClient) sweepRoomState(ctx context.Context) {
	if c.Main.Bridge == nil || c.Main.Bridge.DB == nil {
		return
	}
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		c.UserLogin.Log.Err(err).Msg("Failed to list rooms to send their room state")
		return
	}
	for _, row := range rows {
		if row.Receiver != c.UserLogin.ID {
			continue
		}
		if _, ok := row.Metadata.(*PortalMetadata); !ok {
			continue
		}
		portal := c.loadedPortal(ctx, row)
		c.markGeneratedName(ctx, portal)
		c.publishCapabilities(ctx, portal)
	}
}

// existingPortal is the bridge's copy of a room's portal, or nil when the
// room does not exist yet.
func (c *EmailClient) existingPortal(ctx context.Context, key networkid.PortalKey) *bridgev2.Portal {
	if c.Main.Bridge == nil || c.Main.Bridge.DB == nil {
		return nil
	}
	row, err := c.Main.Bridge.DB.Portal.GetByKey(ctx, key)
	if err != nil || row == nil {
		return nil
	}
	return c.loadedPortal(ctx, row)
}

// loadedPortal is the bridge's live copy of a portal row, so a change to its
// metadata is not overwritten by a stale cached copy.
func (c *EmailClient) loadedPortal(ctx context.Context, row *database.Portal) *bridgev2.Portal {
	if c.existingPortalFunc != nil {
		return c.existingPortalFunc(ctx, row)
	}
	portal, err := c.Main.Bridge.GetExistingPortalByKey(ctx, row.PortalKey)
	if err != nil {
		c.UserLogin.Log.Err(err).Str("portal_id", string(row.ID)).Msg("Failed to load portal")
		return nil
	}
	return portal
}
