package connector

// Mail forwarded by an alias service (ruling 23 amendment, Grayson,
// 2026-12-06). addy.io forwards mail sent to an alias with From rewritten
// to a reply address at the alias's own domain, alias+sender=domain@alias
// domain, so with a wildcard identity for that domain the bridge took it
// for mail the user wrote and put it in the note-to-self room. Such mail
// is someone else's and is not bridged at all (routeEmail). It is known by
// the headers addy.io adds to every forward (X-AnonAddy-Original-Sender,
// X-AnonAddy-Original-From-Header, from its ForwardEmail mailable), not by
// the shape of the address.
//
// clean-alias-mail is the one-time tidy for forwards bridged before that:
// it lists by default and with --apply redacts them, drops their rows and
// takes the aliases' ghosts out of the rooms. Only note-to-self rooms are
// looked at, and only mail Fastmail still has and marks as a forward is
// removed.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// isAliasForward reports mail an alias service forwarded.
func isAliasForward(e *jmap.Email) bool {
	return e.AnonAddySender != "" || e.AnonAddyFrom != ""
}

// aliasForwardProperties is what the tidy reads to recognise a forward.
var aliasForwardProperties = []string{
	"id", "from", "subject",
	"header:X-AnonAddy-Original-Sender:asText", "header:X-AnonAddy-Original-From-Header:asText",
}

// selfRoomMail is one note-to-self room's bridged emails.
type selfRoomMail struct {
	portal *database.Portal
	// parts by email id, and the ids in time order.
	parts map[string][]*database.Message
	order []string
}

func (c *EmailClient) selfRoomMail(ctx context.Context) ([]*selfRoomMail, error) {
	rows, err := c.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b *database.Portal) int { return strings.Compare(string(a.MXID), string(b.MXID)) })
	var out []*selfRoomMail
	for _, p := range rows {
		if p.Receiver != c.UserLogin.ID || c.selfAddress(p.ID) == "" {
			continue
		}
		msgs, err := c.Main.Bridge.DB.Message.GetMessagesBetweenTimeQuery(ctx, p.PortalKey, time.Unix(0, 0), time.Now().AddDate(1, 0, 0))
		if err != nil {
			return nil, err
		}
		room := &selfRoomMail{portal: p, parts: map[string][]*database.Message{}}
		for _, m := range msgs {
			if isPendingMessageID(m.ID) {
				continue
			}
			emailID := string(m.ID)
			if _, ok := room.parts[emailID]; !ok {
				room.order = append(room.order, emailID)
			}
			room.parts[emailID] = append(room.parts[emailID], m)
		}
		out = append(out, room)
	}
	return out, nil
}

// cleanAliasMail finds alias-service forwards bridged into this login's
// note-to-self rooms and, with apply, removes them. It returns a report
// for the command's reply.
func (c *EmailClient) cleanAliasMail(ctx context.Context, apply bool) string {
	rooms, err := c.selfRoomMail(ctx)
	if err != nil {
		return fmt.Sprintf("Failed to list note-to-self rooms: %v", err)
	}
	var found, unchecked, notMarked []string
	total := 0
	for _, room := range rooms {
		if len(room.order) == 0 {
			continue
		}
		emails, err := c.fetchEmails(ctx, room.order, aliasForwardProperties, false)
		if err != nil {
			unchecked = append(unchecked, fmt.Sprintf("%s: not checked (%v)", room.portal.MXID, err))
			continue
		}
		byID := map[string]*jmap.Email{}
		for _, e := range emails {
			byID[e.ID] = e
		}
		own := map[networkid.UserID]bool{c.GetUserID(): true, makeUserID(c.selfAddress(room.portal.ID)): true}
		var remove []string
		ghosts := map[networkid.UserID]bool{}
		for _, emailID := range room.order {
			parts := room.parts[emailID]
			e := byID[emailID]
			switch {
			case e == nil:
				unchecked = append(unchecked, fmt.Sprintf("%s: %s from %s (no longer in Fastmail)", room.portal.MXID, emailID, addressFromUserID(parts[0].SenderID)))
			case isAliasForward(e):
				remove = append(remove, emailID)
				sender := e.AnonAddySender
				if sender == "" {
					sender = e.AnonAddyFrom
				}
				found = append(found, fmt.Sprintf("%s: %s from %s, %q", room.portal.MXID, emailID, sender, e.Subject))
				for _, p := range parts {
					if p.SenderID != "" && !own[p.SenderID] {
						ghosts[p.SenderID] = true
					}
				}
			case !own[parts[0].SenderID]:
				notMarked = append(notMarked, fmt.Sprintf("%s: %s from %s, %q", room.portal.MXID, emailID, firstAddress(e.From), e.Subject))
			}
		}
		total += len(remove)
		if apply && len(remove) > 0 {
			c.removeAliasMail(ctx, room, remove, ghosts)
		}
		var leaving []string
		for g := range ghosts {
			leaving = append(leaving, fmt.Sprintf("%s: ghost %s leaves", room.portal.MXID, c.Main.Bridge.Matrix.FormatGhostMXID(g)))
		}
		slices.Sort(leaving)
		found = append(found, leaving...)
	}
	var b strings.Builder
	switch {
	case total == 0:
		b.WriteString("No forwarded mail in note-to-self rooms.")
	case apply:
		fmt.Fprintf(&b, "Removed %d forwarded email(s):\n%s", total, strings.Join(found, "\n"))
	default:
		fmt.Fprintf(&b, "%d forwarded email(s) in note-to-self rooms:\n%s\n\nRun again with --apply to remove them.", total, strings.Join(found, "\n"))
	}
	if len(notMarked) > 0 {
		fmt.Fprintf(&b, "\n\nKept, from another of your addresses but not marked as forwarded:\n%s", strings.Join(notMarked, "\n"))
	}
	if len(unchecked) > 0 {
		fmt.Fprintf(&b, "\n\nKept, could not be checked:\n%s", strings.Join(unchecked, "\n"))
	}
	return b.String()
}

// removeAliasMail redacts the emails' events, drops their message,
// email_room and email_copy rows and their threads' room (unless a kept
// email is in the same thread), and has the ghosts leave the room.
func (c *EmailClient) removeAliasMail(ctx context.Context, room *selfRoomMail, emailIDs []string, ghosts map[networkid.UserID]bool) {
	log := c.UserLogin.Log
	removed := map[string]bool{}
	threads := map[string]bool{}
	for _, emailID := range emailIDs {
		removed[emailID] = true
		for _, p := range room.parts[emailID] {
			if !p.HasFakeMXID() {
				c.out.redact(ctx, room.portal.MXID, p.MXID, "Forwarded by an alias service, not a note to self")
			}
			if meta, ok := p.Metadata.(*MessageMetadata); ok && meta.ThreadID != "" {
				threads[meta.ThreadID] = true
			}
		}
		if err := c.Main.Bridge.DB.Message.DeleteAllParts(ctx, c.UserLogin.ID, makeMessageID(emailID)); err != nil {
			log.Err(err).Str("email_id", emailID).Msg("Failed to delete a forwarded email's message rows")
		}
		if err := c.store.forgetEmail(ctx, emailID); err != nil {
			log.Err(err).Str("email_id", emailID).Msg("Failed to forget a forwarded email's room")
		}
	}
	for emailID, parts := range room.parts {
		if removed[emailID] {
			continue
		}
		for _, p := range parts {
			if meta, ok := p.Metadata.(*MessageMetadata); ok {
				delete(threads, meta.ThreadID)
			}
		}
	}
	for thread := range threads {
		if err := c.store.forgetThread(ctx, thread, room.portal.ID); err != nil {
			log.Err(err).Str("thread_id", thread).Msg("Failed to forget a forwarded email's thread")
		}
	}
	for g := range ghosts {
		c.out.leave(ctx, room.portal.MXID, c.Main.Bridge.Matrix.FormatGhostMXID(g), "Alias address, not a person in this chat")
	}
}

// redact removes an event as the bridge bot.
func (o bridgeOutbox) redact(ctx context.Context, roomID id.RoomID, evt id.EventID, reason string) {
	_, err := o.br().Bot.SendMessage(ctx, roomID, event.EventRedaction, &event.Content{
		Parsed: &event.RedactionEventContent{Redacts: evt, Reason: reason},
	}, nil)
	if err != nil {
		o.br().Log.Err(err).Stringer("event_id", evt).Msg("Failed to redact an event")
	}
}

// leave takes a user out of a room: the bridge bot kicks them.
func (o bridgeOutbox) leave(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) {
	_, err := o.br().Bot.SendState(ctx, roomID, event.StateMember, userID.String(), &event.Content{
		Parsed: &event.MemberEventContent{Membership: event.MembershipLeave, Reason: reason},
	}, time.Time{})
	if err != nil {
		o.br().Log.Err(err).Stringer("user_id", userID).Msg("Failed to remove a ghost from a room")
	}
}
