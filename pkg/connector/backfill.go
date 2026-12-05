package connector

// History (ruling 3). bridgev2 asks for the newest emails when a room is
// created (forward, no anchor) and for older ones through its backfill queue
// (backward from the oldest bridged message). Each page queries the
// conversation's addresses newest first, outside Trash and Spam, and keeps
// only the emails that route to this room, so history lands where the same
// mail would have landed live.

import (
	"context"
	"errors"
	"slices"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// backfillPageSize is how many query results are read per round while
// collecting a page of emails that belong to the room.
const backfillPageSize = 100

var _ bridgev2.BackfillingNetworkAPI = (*EmailClient)(nil)

func (c *EmailClient) mediaUploaderFor() mediaUploader {
	if c.uploader != nil {
		return c.uploader
	}
	return c.Main.Bridge.Bot
}

// conversationAddresses lists the addresses whose mail can belong to a room.
func (c *EmailClient) conversationAddresses(ctx context.Context, portal *bridgev2.Portal) ([]string, error) {
	if isGroupPortal(portal.ID) {
		people, err := c.store.groupPeople(ctx, portal.ID)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, key := range people {
			out = append(out, c.personFromKey(key).Emails...)
		}
		return out, nil
	}
	rows, err := c.store.addresses(ctx, portal.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Address)
	}
	return out, nil
}

func (c *EmailClient) backfillFilter(addresses []string, before, after *time.Time) any {
	var any_ []any
	for _, a := range addresses {
		any_ = append(any_,
			jmap.EmailFilter{From: a}, jmap.EmailFilter{To: a},
			jmap.EmailFilter{CC: a}, jmap.EmailFilter{BCC: a})
	}
	var skip []string
	for _, role := range []string{"trash", "junk"} {
		if id := c.mailbox(role); id != "" {
			skip = append(skip, id)
		}
	}
	base := jmap.EmailFilter{InMailboxOtherThan: skip, Before: before, After: after}
	return jmap.FilterOperator{Operator: "AND", Conditions: []any{
		base,
		jmap.FilterOperator{Operator: "OR", Conditions: any_},
	}}
}

func (c *EmailClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	portal := params.Portal
	addresses, err := c.conversationAddresses(ctx, portal)
	if err != nil {
		return nil, err
	}
	resp := &bridgev2.FetchMessagesResponse{Forward: params.Forward}
	if len(addresses) == 0 {
		return resp, nil
	}
	count := params.Count
	var before, after *time.Time
	if maxAge := c.Main.Config.MaxAge(); maxAge > 0 {
		t := nowFunc().Add(-maxAge)
		after = &t
	}
	query := jmap.EmailQuery{Sort: []jmap.Comparator{{Property: "receivedAt"}}, Limit: backfillPageSize}
	switch {
	case params.Forward && params.AnchorMessage == nil:
		if n := c.Main.Config.Backfill.InitialBatch; n > 0 && (count == 0 || n < count) {
			count = n
		}
		// More history comes through the backfill queue.
		resp.HasMore = true
	case params.Forward:
		t := params.AnchorMessage.Timestamp
		if after == nil || t.After(*after) {
			after = &t
		}
	case params.Cursor != "":
		query.Anchor = string(params.Cursor)
		query.AnchorOffset = 1
	case params.AnchorMessage != nil:
		t := params.AnchorMessage.Timestamp
		before = &t
	}
	if count <= 0 {
		count = 50
	}
	query.Filter = c.backfillFilter(addresses, before, after)

	var emails []*jmap.Email
	lastSeen := ""
	exhausted := false
	for len(emails) < count {
		res, err := c.API.QueryEmails(ctx, query)
		var me *jmap.MethodError
		if errors.As(err, &me) && me.Type == "anchorNotFound" {
			exhausted = true
			break
		} else if err != nil {
			return nil, err
		}
		if len(res.IDs) == 0 {
			exhausted = true
			break
		}
		page, err := c.fetchEmails(ctx, res.IDs, nil, true)
		if err != nil {
			return nil, err
		}
		for _, e := range page {
			if len(emails) >= count {
				break
			}
			lastSeen = e.ID
			if params.Forward && params.AnchorMessage != nil && makeMessageID(e.ID) == params.AnchorMessage.ID {
				continue
			}
			if classifyEmail(e) == mailBounce {
				continue
			}
			r, err := c.routeEmail(ctx, e)
			if err != nil {
				return nil, err
			}
			if r == nil || r.portalID != portal.ID || !c.claimEmail(ctx, e.ID, portal.ID) {
				continue
			}
			if err = c.recordRoute(ctx, e, r); err != nil {
				return nil, err
			}
			emails = append(emails, e)
		}
		if res.Position+len(res.IDs) >= res.Total {
			exhausted = lastSeen == res.IDs[len(res.IDs)-1]
			break
		}
		query.Anchor = lastSeen
		query.AnchorOffset = 1
		query.Position = 0
	}
	if !(params.Forward && params.AnchorMessage == nil) {
		resp.HasMore = !exhausted
	}
	resp.Cursor = networkid.PaginationCursor(lastSeen)

	// Oldest first, as bridgev2 sends them.
	slices.Reverse(emails)
	firsts := c.threadFirsts(ctx, emails)
	up := c.mediaUploaderFor()
	for _, e := range emails {
		from := firstAddress(e.From)
		cm, err := c.convertEmail(ctx, up, portal.MXID, e, convertOpts{firstInThread: firsts[e.ID]})
		if err != nil {
			return nil, err
		}
		resp.Messages = append(resp.Messages, &bridgev2.BackfillMessage{
			ConvertedMessage: cm,
			Sender:           c.senderFor(from),
			ID:               makeMessageID(e.ID),
			Timestamp:        e.ReceivedAt,
		})
	}
	return resp, nil
}
