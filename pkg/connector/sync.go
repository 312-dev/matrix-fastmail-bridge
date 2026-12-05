package connector

// State shared both ways (rulings 11, 12): read state, Fastmail's flag as a
// Matrix pin, and deletes. Each email's last known Fastmail state is kept in
// its message metadata, so a change the bridge made itself comes back from
// Email/changes as no change at all.

import (
	"context"
	"slices"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

var _ bridgev2.ReadReceiptHandlingNetworkAPI = (*EmailClient)(nil)

var updateProperties = []string{"id", "threadId", "keywords", "mailboxIds"}

// textPart is the part of a bridged email that carries its state: the text
// part of incoming mail, the first message of mail sent from Matrix.
func (c *EmailClient) textPart(ctx context.Context, emailID string) *database.Message {
	if c.Main.Bridge == nil {
		return nil
	}
	row, err := c.Main.Bridge.DB.Message.GetPartByID(ctx, c.UserLogin.ID, makeMessageID(emailID), partText)
	if err != nil || row == nil {
		return nil
	}
	if _, ok := row.Metadata.(*MessageMetadata); !ok {
		return nil
	}
	return row
}

// isTrashed reports mail Fastmail holds only in Trash or Spam.
func (c *EmailClient) isTrashed(e *jmap.Email) bool {
	trash, junk := c.mailbox("trash"), c.mailbox("junk")
	if len(e.MailboxIDs) == 0 {
		return false
	}
	for mb, in := range e.MailboxIDs {
		if in && mb != trash && mb != junk {
			return false
		}
	}
	return true
}

func (c *EmailClient) handleUpdated(ctx context.Context, ids []string) error {
	var known []string
	for _, emailID := range ids {
		if c.textPart(ctx, emailID) != nil {
			known = append(known, emailID)
		}
	}
	if len(known) == 0 {
		return nil
	}
	emails, err := c.fetchEmails(ctx, known, updateProperties, false)
	if err != nil {
		return err
	}
	cfg := c.Main.Config
	for _, e := range emails {
		row := c.textPart(ctx, e.ID)
		if row == nil {
			continue
		}
		meta := row.Metadata.(*MessageMetadata)
		if cfg.SyncDeletes && c.isTrashed(e) {
			c.queueRemove(row)
			continue
		}
		seen, flagged := e.Keywords["$seen"], e.Keywords["$flagged"]
		changed := false
		if seen != meta.Seen {
			meta.Seen, changed = seen, true
			if seen && cfg.SyncReadState && !meta.FromMe {
				c.queue(&simplevent.Receipt{
					EventMeta: simplevent.EventMeta{
						Type:      bridgev2.RemoteEventReadReceipt,
						PortalKey: row.Room,
						Sender:    bridgev2.EventSender{IsFromMe: true, SenderLogin: c.UserLogin.ID, Sender: c.GetUserID()},
					},
					LastTarget: row.ID,
					ReadUpTo:   row.Timestamp,
				})
			}
		}
		if flagged != meta.Flagged {
			meta.Flagged, changed = flagged, true
			if cfg.SyncFlagsAsPins {
				c.setPinned(ctx, row, flagged)
			}
		}
		if changed {
			if err = c.Main.Bridge.DB.Message.Update(ctx, row); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *EmailClient) handleDestroyed(ctx context.Context, ids []string) error {
	if !c.Main.Config.SyncDeletes {
		return nil
	}
	for _, emailID := range ids {
		if row := c.textPart(ctx, emailID); row != nil {
			c.queueRemove(row)
		}
	}
	return nil
}

func (c *EmailClient) queueRemove(row *database.Message) {
	c.queue(&simplevent.MessageRemove{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventMessageRemove,
			PortalKey: row.Room,
			Sender:    bridgev2.EventSender{IsFromMe: true, SenderLogin: c.UserLogin.ID, Sender: c.GetUserID()},
		},
		TargetMessage: row.ID,
	})
}

// setPinned pins or unpins a message's event in its room.
func (c *EmailClient) setPinned(ctx context.Context, row *database.Message, pinned bool) {
	if err := c.out.pin(ctx, row.Room, row.MXID, pinned); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to change pinned events")
	}
}

func (o bridgeOutbox) pin(ctx context.Context, room networkid.PortalKey, target id.EventID, pinned bool) error {
	conn, ok := o.br().Matrix.(*matrix.Connector)
	if !ok {
		return nil
	}
	portal, err := o.br().GetExistingPortalByKey(ctx, room)
	if err != nil || portal == nil || portal.MXID == "" {
		return err
	}
	roomID := portal.MXID
	var content event.PinnedEventsEventContent
	_ = conn.Bot.StateEvent(ctx, roomID, event.StatePinnedEvents, "", &content)
	has := slices.Contains(content.Pinned, target)
	if has == pinned {
		return nil
	}
	if pinned {
		content.Pinned = append(content.Pinned, target)
	} else {
		content.Pinned = slices.DeleteFunc(content.Pinned, func(e id.EventID) bool { return e == target })
	}
	_, err = conn.Bot.SendStateEvent(ctx, roomID, event.StatePinnedEvents, "", &content)
	return err
}

// HandleMatrixReadReceipt marks the emails read up to the receipt as seen
// in Fastmail (ruling 11). It never sends a read receipt email.
func (c *EmailClient) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	if !c.Main.Config.SyncReadState {
		return nil
	}
	rows, err := c.Main.Bridge.DB.Message.GetMessagesBetweenTimeQuery(ctx, msg.Portal.PortalKey, msg.LastRead, msg.ReadUpTo)
	if err != nil {
		return err
	}
	if msg.ExactMessage != nil && !slices.ContainsFunc(rows, func(r *database.Message) bool { return r.RowID == msg.ExactMessage.RowID }) {
		rows = append(rows, msg.ExactMessage)
	}
	patch := map[string]jmap.PatchObject{}
	var touched []*database.Message
	for _, row := range rows {
		meta, ok := row.Metadata.(*MessageMetadata)
		if !ok || row.PartID != partText || meta.Seen || meta.FromMe || isPendingMessageID(row.ID) {
			continue
		}
		patch[string(row.ID)] = jmap.PatchObject{"keywords/$seen": true}
		meta.Seen = true
		touched = append(touched, row)
	}
	if len(patch) == 0 {
		return nil
	}
	if _, err = c.API.UpdateEmails(ctx, patch); err != nil {
		return err
	}
	for _, row := range touched {
		if err = c.Main.Bridge.DB.Message.Update(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// handlePinnedEvents flags in Fastmail the emails pinned in a room and
// unflags the ones unpinned (ruling 11). bridgev2 does not route
// m.room.pinned_events to connectors, so the bridge listens for it on the
// appservice event processor.
func (c *EmailClient) handlePinnedEvents(ctx context.Context, portal *bridgev2.Portal, prev, now []id.EventID) error {
	patch := map[string]jmap.PatchObject{}
	var touched []*database.Message
	mark := func(evtID id.EventID, flagged bool) {
		row, err := c.Main.Bridge.DB.Message.GetPartByMXID(ctx, evtID)
		if err != nil || row == nil || row.Room != portal.PortalKey || isPendingMessageID(row.ID) {
			return
		}
		if row.PartID != partText {
			if row = c.textPart(ctx, string(row.ID)); row == nil {
				return
			}
		}
		meta := row.Metadata.(*MessageMetadata)
		if meta.Flagged == flagged {
			return
		}
		meta.Flagged = flagged
		patch[string(row.ID)] = jmap.PatchObject{"keywords/$flagged": flagged}
		touched = append(touched, row)
	}
	for _, e := range now {
		if !slices.Contains(prev, e) {
			mark(e, true)
		}
	}
	for _, e := range prev {
		if !slices.Contains(now, e) {
			mark(e, false)
		}
	}
	if len(patch) == 0 {
		return nil
	}
	for k, p := range patch {
		if p["keywords/$flagged"] == false {
			patch[k] = jmap.PatchObject{"keywords/$flagged": nil}
		}
	}
	if _, err := c.API.UpdateEmails(ctx, patch); err != nil {
		return err
	}
	for _, row := range touched {
		if err := c.Main.Bridge.DB.Message.Update(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

func (ec *EmailConnector) registerMatrixHandlers() {
	conn, ok := ec.Bridge.Matrix.(*matrix.Connector)
	if !ok || conn.EventProcessor == nil {
		return
	}
	conn.EventProcessor.On(event.StatePinnedEvents, func(ctx context.Context, evt *event.Event) {
		if !ec.Config.SyncFlagsAsPins || evt.Sender == conn.Bot.UserID {
			return
		}
		portal, err := ec.Bridge.GetPortalByMXID(ctx, evt.RoomID)
		if err != nil || portal == nil {
			return
		}
		login := ec.Bridge.GetCachedUserLoginByID(portal.Receiver)
		if login == nil {
			return
		}
		client, ok := login.Client.(*EmailClient)
		if !ok {
			return
		}
		_ = evt.Content.ParseRaw(evt.Type)
		var now []id.EventID
		if c, ok := evt.Content.Parsed.(*event.PinnedEventsEventContent); ok {
			now = c.Pinned
		}
		var prev []id.EventID
		if evt.Unsigned.PrevContent != nil {
			_ = evt.Unsigned.PrevContent.ParseRaw(evt.Type)
			if c, ok := evt.Unsigned.PrevContent.Parsed.(*event.PinnedEventsEventContent); ok {
				prev = c.Pinned
			}
		}
		if err = client.handlePinnedEvents(ctx, portal, prev, now); err != nil {
			login.Log.Err(err).Msg("Failed to sync pins to Fastmail flags")
		}
	})
}
