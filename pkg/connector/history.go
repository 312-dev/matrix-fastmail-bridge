package connector

// History for a room someone is waiting on. bridgev2 runs a new room's
// first (forward) backfill inside room creation, so the provisioning call
// that asked for the room answers only once that history is in it: for
// Seam's New Chat (create_dm), Fastmail's query plus sending every email,
// 12 s live on 2026-12-06 with the client blocked on "Loading...".
//
// A room created for create_dm (or resolve_identifier with createChat, or
// the start-chat command) is therefore marked HistoryPending, and its
// creation queues a chat resync into the room's own event queue before it
// asks the homeserver for the room. The creation's own backfill returns
// nothing at once; the resync, handled right after the creation, runs the
// same forward backfill (newest initial_batch, oldest first, the same
// routing and dedupe). The room's events are handled one at a time in the
// order queued, so live mail that arrives while the room is being made,
// and a message the user sends as soon as it exists, both go out after the
// history, and every history event is older than them. The mark is
// cleared only once the history is sent; at connect, a room still marked
// (the bridge stopped first) is queued again, before live mail.

import (
	"context"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
)

// deferredHistory is the bundled backfill data of the resync that sends a
// waited-on room's history.
type deferredHistory struct{}

// deferHistory makes a room created from info HistoryPending and queues
// its history. A room that already exists is left alone. bridgev2 applies
// info inside room creation, before the room exists.
func (c *EmailClient) deferHistory(info *bridgev2.ChatInfo) {
	extra := info.ExtraUpdates
	info.ExtraUpdates = func(ctx context.Context, portal *bridgev2.Portal) bool {
		changed := extra != nil && extra(ctx, portal)
		if portal.MXID == "" {
			portal.Metadata.(*PortalMetadata).HistoryPending = true
			c.queueHistory(portal.PortalKey)
			changed = true
		}
		return changed
	}
}

// queueHistory queues the resync that sends a room's first history.
func (c *EmailClient) queueHistory(key networkid.PortalKey) {
	c.queue(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventChatResync,
			PortalKey: key,
			LogContext: func(lc zerolog.Context) zerolog.Context {
				return lc.Str("history", "deferred")
			},
		},
		CheckNeedsBackfillFunc: func(context.Context, *database.Message) (bool, error) { return true, nil },
		BundledBackfillData:    deferredHistory{},
	})
}

// deferredFetch answers a forward backfill of a HistoryPending room. It
// reports handled when the fetch is not to run now: the creation's own
// fetch (its resync is already queued) or a resync that finds the history
// already sent. Otherwise it returns the callback that clears the mark
// once the fetched history is sent.
func (c *EmailClient) deferredFetch(ctx context.Context, params bridgev2.FetchMessagesParams) (handled bool, done func()) {
	portal := params.Portal
	pm := portal.Metadata.(*PortalMetadata)
	_, resync := params.BundledData.(deferredHistory)
	switch {
	case !params.Forward:
		return false, nil
	case !resync && pm.HistoryPending && params.AnchorMessage == nil:
		zerolog.Ctx(ctx).Debug().Msg("Room is waited on; sending its history after creation")
		return true, nil
	case resync && !pm.HistoryPending:
		return true, nil
	case resync:
		return false, func() {
			pm.HistoryPending = false
			c.savePortal(ctx, portal)
		}
	}
	return false, nil
}

// resumeHistory queues the history of every room of this login still
// marked HistoryPending.
func (c *EmailClient) resumeHistory(ctx context.Context) {
	if c.Main.Bridge == nil || c.Main.Bridge.DB == nil {
		return
	}
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		c.UserLogin.Log.Err(err).Msg("Failed to list rooms waiting for history")
		return
	}
	for _, row := range rows {
		if pm, ok := row.Metadata.(*PortalMetadata); ok && row.Receiver == c.UserLogin.ID && pm.HistoryPending {
			c.UserLogin.Log.Info().Str("portal_id", string(row.ID)).Msg("Sending history the room was created without")
			c.queueHistory(row.PortalKey)
		}
	}
}
