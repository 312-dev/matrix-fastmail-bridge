package connector

// Live mail (ruling 4). One EventSource connection to Fastmail tells the
// bridge when the Email or ContactCard state moves; the bridge then asks for
// Email/changes since the state it last saved, so a reconnect after any gap
// picks up exactly what was missed. Nothing is polled and no public endpoint
// is needed.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

const (
	changesPageSize = 200
	getBatchSize    = 50
	// catchUpOverlap is how far before the last sync a catch-up query
	// starts when Fastmail can no longer compute changes from the saved
	// state. Messages bridged twice are dropped by id.
	catchUpOverlap = 10 * time.Minute
)

func (c *EmailClient) runPush(ctx context.Context) {
	log := zerolog.Ctx(ctx).With().Str("component", "push").Logger()
	emailTrigger := make(chan struct{}, 1)
	cardTrigger := make(chan struct{}, 1)
	poke := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-emailTrigger:
				if err := c.syncChanges(ctx); err != nil && ctx.Err() == nil {
					log.Err(err).Msg("Failed to sync email changes")
				}
			case <-cardTrigger:
				if err := c.syncCards(ctx); err != nil && ctx.Err() == nil {
					log.Err(err).Msg("Failed to sync contact card changes")
				}
			}
		}
	}()
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		connectedAt := time.Time{}
		err := c.API.RunEventSource(ctx, []string{"Email", "ContactCard"}, 60, func(sc jmap.StateChange) {
			for _, types := range sc.Changed {
				if _, ok := types["Email"]; ok {
					poke(emailTrigger)
				}
				if _, ok := types["ContactCard"]; ok {
					poke(cardTrigger)
				}
			}
		}, func() {
			connectedAt = time.Now()
			c.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
			// Catch up on anything that happened while disconnected.
			poke(emailTrigger)
			poke(cardTrigger)
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, jmap.ErrUnauthorized) {
			c.reportError(err)
			return
		}
		if !connectedAt.IsZero() && time.Since(connectedAt) > time.Minute {
			backoff = 2 * time.Second
		}
		log.Warn().Err(err).Dur("retry_in", backoff).Msg("EventSource connection ended")
		c.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateTransientDisconnect,
			Error:      EmailDisconnected,
			Info:       map[string]any{"go_error": errString(err)},
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// syncChanges brings the bridge up to Fastmail's current Email state.
func (c *EmailClient) syncChanges(ctx context.Context) error {
	c.syncLock.Lock()
	defer c.syncLock.Unlock()
	meta := c.meta()
	if meta.EmailState == "" {
		state, err := c.API.EmailState(ctx)
		if err != nil {
			return err
		}
		meta.EmailState = state
		meta.LastSync = nowFunc().UnixMilli()
		c.saveLogin(ctx)
		return nil
	}
	for {
		ch, err := c.API.EmailChanges(ctx, meta.EmailState, changesPageSize)
		if errors.Is(err, jmap.ErrCannotCalculateChanges) {
			return c.catchUp(ctx)
		} else if err != nil {
			return err
		}
		if err = c.handleCreated(ctx, ch.Created); err != nil {
			return err
		}
		if err = c.handleUpdated(ctx, ch.Updated); err != nil {
			return err
		}
		if err = c.handleDestroyed(ctx, ch.Destroyed); err != nil {
			return err
		}
		meta.EmailState = ch.NewState
		meta.LastSync = nowFunc().UnixMilli()
		c.saveLogin(ctx)
		if !ch.HasMoreChanges || ch.NewState == "" {
			return nil
		}
	}
}

// catchUp replaces a state Fastmail can no longer diff from: everything
// received since shortly before the last sync is handled as new, and the
// saved state jumps to the current one.
func (c *EmailClient) catchUp(ctx context.Context) error {
	meta := c.meta()
	state, err := c.API.EmailState(ctx)
	if err != nil {
		return err
	}
	since := time.UnixMilli(meta.LastSync).Add(-catchUpOverlap)
	zerolog.Ctx(ctx).Warn().Time("since", since).Msg("Fastmail cannot compute changes from the saved state, catching up by date")
	var ids []string
	position := 0
	for {
		res, err := c.API.QueryEmails(ctx, jmap.EmailQuery{
			Filter:   jmap.EmailFilter{After: &since},
			Sort:     []jmap.Comparator{{Property: "receivedAt", IsAscending: true}},
			Position: position,
			Limit:    changesPageSize,
		})
		if err != nil {
			return err
		}
		ids = append(ids, res.IDs...)
		position += len(res.IDs)
		if len(res.IDs) == 0 || position >= res.Total {
			break
		}
	}
	if err = c.handleCreated(ctx, ids); err != nil {
		return err
	}
	meta.EmailState = state
	meta.LastSync = nowFunc().UnixMilli()
	c.saveLogin(ctx)
	return nil
}

func (c *EmailClient) fetchEmails(ctx context.Context, ids []string, properties []string, bodies bool) ([]*jmap.Email, error) {
	var out []*jmap.Email
	for start := 0; start < len(ids); start += getBatchSize {
		end := min(start+getBatchSize, len(ids))
		list, _, _, err := c.API.GetEmails(ctx, ids[start:end], properties, bodies)
		if err != nil {
			return nil, err
		}
		for i := range list {
			out = append(out, &list[i])
		}
	}
	return out, nil
}

// threadFirsts reports, for each email, whether it is the first of its
// thread (ruling 8). Without thread data it falls back to "has no
// In-Reply-To".
func (c *EmailClient) threadFirsts(ctx context.Context, emails []*jmap.Email) map[string]bool {
	out := map[string]bool{}
	var threadIDs []string
	seen := map[string]bool{}
	for _, e := range emails {
		if e.ThreadID != "" && !seen[e.ThreadID] {
			seen[e.ThreadID] = true
			threadIDs = append(threadIDs, e.ThreadID)
		}
	}
	firstOf := map[string]string{}
	if len(threadIDs) > 0 {
		if threads, err := c.API.GetThreads(ctx, threadIDs); err == nil {
			for _, th := range threads {
				if len(th.EmailIDs) > 0 {
					firstOf[th.ID] = th.EmailIDs[0]
				}
			}
		} else {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to fetch threads")
		}
	}
	for _, e := range emails {
		if first, ok := firstOf[e.ThreadID]; ok {
			out[e.ID] = first == e.ID
		} else {
			out[e.ID] = len(e.InReplyTo) == 0
		}
	}
	return out
}

func (c *EmailClient) handleCreated(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	// Wait for a send in progress to record its email id, so its own copy
	// in Sent is not bridged as a new message.
	c.sendLock.Lock()
	ids = c.dropOwnSends(ids)
	c.sendLock.Unlock()
	emails, err := c.fetchEmails(ctx, ids, nil, true)
	if err != nil {
		return err
	}
	firsts := c.threadFirsts(ctx, emails)
	for _, e := range emails {
		if classifyEmail(e) == mailBounce {
			c.handleBounce(ctx, e)
			continue
		}
		r, err := c.routeEmail(ctx, e)
		if err != nil {
			return err
		}
		if r == nil {
			continue
		}
		if err = c.recordRoute(ctx, e, r); err != nil {
			return err
		}
		c.queueEmail(ctx, e, r, convertOpts{firstInThread: firsts[e.ID], joined: r.joined}, true)
	}
	return nil
}

// queueEmail sends an email into its room. live marks mail as it arrives,
// as opposed to history, and updates the room's sending address record.
func (c *EmailClient) queueEmail(ctx context.Context, e *jmap.Email, r *route, opts convertOpts, live bool) {
	from := firstAddress(e.From)
	key := c.portalKey(r.portalID)
	if r.kind == portalKindGroup && (r.newPortal || len(r.joined) > 0) {
		c.syncGhosts(ctx, c.peopleFromKeys(r.people))
		c.queue(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:         bridgev2.RemoteEventChatResync,
				PortalKey:    key,
				CreatePortal: true,
			},
			ChatInfo:        c.groupInfoFor(ctx, c.existingPortal(ctx, key), r.people),
			LatestMessageTS: e.ReceivedAt,
		})
	}
	if !r.fromMe {
		c.refreshSenderName(ctx, e)
	}
	if r.self && !c.claimSelfCopy(ctx, e) {
		zerolog.Ctx(ctx).Debug().Str("email_id", e.ID).Msg("Another copy of this note to self is already bridged")
		return
	}
	if !c.claimEmail(ctx, e.ID, r.portalID) {
		zerolog.Ctx(ctx).Debug().Str("email_id", e.ID).Msg("Email is already in another room")
		return
	}
	c.queue(&simplevent.Message[*jmap.Email]{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventMessage,
			PortalKey: key,
			Sender:    c.senderFor(from),
			Timestamp: e.ReceivedAt,
			// A routed person room is a started chat whose room may not exist
			// yet: VIP rooms wait for their first mail (ensureVIPRooms).
			CreatePortal: true,
			// Rooms get their identifiers state event (and a group its
			// generated-name marker) with their first message; each is only
			// sent again when its content changes.
			PostHandleFunc: c.publishRoomState,
			LogContext: func(lc zerolog.Context) zerolog.Context {
				return lc.Str("email_id", e.ID).Str("thread_id", e.ThreadID)
			},
		},
		ID:   makeMessageID(e.ID),
		Data: e,
		ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, e *jmap.Email) (*bridgev2.ConvertedMessage, error) {
			if live {
				c.observeLive(ctx, portal, e, r)
			}
			return c.convertEmail(ctx, intent, portal.MXID, e, opts)
		},
	})
}

// refreshSenderName keeps a cardless sender's name in step with the display
// name their mail carries (ruling 13).
func (c *EmailClient) refreshSenderName(ctx context.Context, e *jmap.Email) {
	if c.Main.Bridge == nil || len(e.From) == 0 {
		return
	}
	p := c.dir.personFor(e.From[0].Email, e.From[0].Name)
	if p.CardID != "" || p.Name == "" {
		return
	}
	c.syncGhosts(ctx, []*person{p})
}

// handleBounce attaches a delivery failure to the user's own message
// (ruling 22). The bounce itself is not bridged.
func (c *EmailClient) handleBounce(ctx context.Context, e *jmap.Email) {
	log := zerolog.Ctx(ctx)
	msgID := ""
	var walk func(p *jmap.BodyPart)
	walk = func(p *jmap.BodyPart) {
		if p == nil || msgID != "" {
			return
		}
		switch strings.ToLower(p.Type) {
		case "message/rfc822", "text/rfc822-headers", "message/rfc822-headers", "message/global", "message/global-headers":
			if raw, err := c.API.Download(ctx, p.BlobID, "message/rfc822", "original.eml"); err == nil {
				msgID = originalMessageID(raw)
			}
		}
		for i := range p.SubParts {
			walk(&p.SubParts[i])
		}
	}
	walk(e.BodyStructure)
	if msgID == "" && len(e.InReplyTo) > 0 {
		msgID = e.InReplyTo[0]
	}
	if msgID == "" {
		log.Debug().Str("email_id", e.ID).Msg("Bounce without a recognisable original message")
		return
	}
	// A header condition matches when the header contains the value
	// (RFC 8621 section 4.4.1), so the id without brackets finds it.
	res, err := c.API.QueryEmails(ctx, jmap.EmailQuery{
		Filter: jmap.EmailFilter{Header: []string{"Message-ID", msgID}},
		Limit:  1,
	})
	if err != nil || len(res.IDs) == 0 {
		log.Debug().Str("email_id", e.ID).Msg("Bounce for an email that is not in the mailbox")
		return
	}
	reason := strings.TrimSpace(e.Preview)
	if len(reason) > 300 {
		reason = reason[:300] + "…"
	}
	c.markBounced(ctx, res.IDs[0], reason)
}

// dropOwnSends removes the ids of emails the bridge itself just sent.
// Called with sendLock held.
func (c *EmailClient) dropOwnSends(ids []string) []string {
	cutoff := nowFunc().Add(-time.Hour)
	for id, at := range c.sentIDs {
		if at.Before(cutoff) {
			delete(c.sentIDs, id)
		}
	}
	out := ids[:0:0]
	for _, id := range ids {
		if _, own := c.sentIDs[id]; !own {
			out = append(out, id)
		}
	}
	return out
}

// markBouncedInRoom shows a bounce on the user's own message: a failed
// message status, which bridgev2 turns into its standard error notice, and
// the bridge bot's ⚠️ reaction.
func (c *EmailClient) markBouncedInRoom(ctx context.Context, emailID, reason string) {
	br := c.Main.Bridge
	parts, err := br.DB.Message.GetAllPartsByID(ctx, c.UserLogin.ID, makeMessageID(emailID))
	if err != nil || len(parts) == 0 {
		return
	}
	text := "Delivery failed"
	if reason != "" {
		text += ": " + reason
	}
	reacted := false
	for _, part := range parts {
		if part.PartID == partOriginal || part.MXID == "" {
			continue
		}
		portal, err := br.GetExistingPortalByKey(ctx, part.Room)
		if err != nil || portal == nil || portal.MXID == "" {
			continue
		}
		br.Matrix.SendMessageStatus(ctx, &bridgev2.MessageStatus{
			Status:      event.MessageStatusFail,
			ErrorReason: event.MessageStatusGenericError,
			Message:     text,
			IsCertain:   true,
			SendNotice:  true,
		}, &bridgev2.MessageStatusEventInfo{
			RoomID:        portal.MXID,
			SourceEventID: part.MXID,
			EventType:     event.EventMessage,
			MessageType:   event.MsgText,
			Sender:        part.SenderMXID,
		})
		if !reacted {
			reacted = true
			_, err = br.Bot.SendMessage(ctx, portal.MXID, event.EventReaction, &event.Content{
				Parsed: &event.ReactionEventContent{RelatesTo: event.RelatesTo{Type: event.RelAnnotation, EventID: part.MXID, Key: "⚠️"}},
			}, nil)
			if err != nil {
				zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to react to a bounced message")
			}
		}
	}
}

// syncCards applies contact card edits made anywhere (ruling 1a) to the
// rooms that follow those cards and to the ghosts whose names or pictures
// they change.
func (c *EmailClient) syncCards(ctx context.Context) error {
	meta := c.meta()
	if meta.CardState == "" {
		return c.loadCards(ctx)
	}
	ch, err := c.API.CardChanges(ctx, meta.CardState)
	var changedIDs, destroyed []string
	if errors.Is(err, jmap.ErrCannotCalculateChanges) {
		if err = c.loadCards(ctx); err != nil {
			return err
		}
		c.dir.lock.RLock()
		for id := range c.dir.cards {
			changedIDs = append(changedIDs, id)
		}
		c.dir.lock.RUnlock()
	} else if err != nil {
		return err
	} else {
		changedIDs = append(append(changedIDs, ch.Created...), ch.Updated...)
		destroyed = ch.Destroyed
		var cards []jmap.Card
		if len(changedIDs) > 0 {
			if cards, _, err = c.API.GetCards(ctx, changedIDs); err != nil {
				return err
			}
		}
		c.dir.update(cards, destroyed)
		meta.CardState = ch.NewState
	}
	c.saveLogin(ctx)
	if len(changedIDs) > 0 || len(destroyed) > 0 {
		// Before discovery, so it routes by the group rooms' current people.
		c.resyncGroups(ctx)
	}
	if err = c.ensureRooms(ctx); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to create rooms for VIPs and past group threads")
	}
	if c.Main.Bridge == nil || (len(changedIDs) == 0 && len(destroyed) == 0) {
		return nil
	}
	// A change can move an address to another card (a VIP group edit, a
	// card destroyed) as well as rename one, so every ghost is checked, not
	// only those of the rooms that follow a touched card.
	c.resyncGhosts(ctx)
	touched := map[string]bool{}
	for _, id := range append(changedIDs, destroyed...) {
		touched[id] = true
	}
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		pm, ok := row.Metadata.(*PortalMetadata)
		// A note-to-self room follows no card, even the user's own.
		if !ok || row.Receiver != c.UserLogin.ID || pm.Kind == portalKindGroup || c.selfAddress(row.ID) != "" {
			continue
		}
		portal := c.loadedPortal(ctx, row)
		if portal == nil {
			continue
		}
		pm = portal.Metadata.(*PortalMetadata)
		cardID := pm.CardID
		if cardID == "" {
			// A bare-address room whose address is now on a card.
			rows, err := c.store.addresses(ctx, portal.ID)
			if err != nil || len(rows) == 0 {
				continue
			}
			cardID = c.dir.personFor(rows[0].Address, "").CardID
		}
		if cardID == "" || !touched[cardID] {
			continue
		}
		changed, err := c.applyCardToPortal(ctx, portal.ID, pm, c.dir.card(cardID))
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to apply contact card edit")
			continue
		}
		if !changed {
			continue
		}
		if err = portal.Save(ctx); err != nil {
			return err
		}
		c.portalAddressesChanged(ctx, portal)
	}
	return nil
}

// portalAddressesChanged refreshes a person room after its addresses moved:
// the ghost's name and identifiers, and the identifiers state event.
func (c *EmailClient) portalAddressesChanged(ctx context.Context, portal *bridgev2.Portal) {
	pm := portal.Metadata.(*PortalMetadata)
	p, err := c.portalPerson(ctx, portal.ID, pm)
	if err != nil {
		return
	}
	c.syncGhosts(ctx, []*person{p})
	c.queue(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventChatResync, PortalKey: portal.PortalKey},
		ChatInfo:  c.personChatInfo(p, pm.CardID),
	})
	c.publishIdentifiers(ctx, portal)
}

// observeLive keeps a room's sending-address record current (ruling 6). In
// a person room: their address the email came from, and the user's address
// it was sent to. In any room: an identity the user sent from in Fastmail
// itself becomes the room's choice (chosen_by "fastmail").
func (c *EmailClient) observeLive(ctx context.Context, portal *bridgev2.Portal, e *jmap.Email, r *route) {
	pm, ok := portal.Metadata.(*PortalMetadata)
	if !ok {
		return
	}
	if r.fromMe {
		// Sent from Fastmail itself (the bridge's own sends never get here):
		// another identity there becomes the room's choice, as an iMessage
		// send from an Apple device does.
		from := firstAddress(e.From)
		if _, current := c.sendingIdentity(pm); from != "" && from != current && c.sendableAddress(from) != "" {
			pm.Chosen, pm.ChosenBy = from, chosenByFastmail
			c.savePortal(ctx, portal)
		}
		return
	}
	if pm.Kind == portalKindGroup {
		return
	}
	changed := false
	if from := firstAddress(e.From); from != "" && from != pm.TheirLast {
		pm.TheirLast, changed = from, true
	}
	for _, a := range append(addressList(e.To), addressList(e.CC)...) {
		if c.isMine(a) {
			if a != pm.Addressed {
				pm.Addressed, changed = a, true
			}
			break
		}
	}
	if changed {
		c.savePortal(ctx, portal)
	}
}
