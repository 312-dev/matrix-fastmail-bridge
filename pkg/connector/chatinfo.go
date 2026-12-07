package connector

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
)

func (c *EmailClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	meta := portal.Metadata.(*PortalMetadata)
	if meta.Kind == portalKindGroup || isGroupPortal(portal.ID) {
		return c.groupInfoFor(ctx, portal, meta.People), nil
	}
	p, err := c.portalPerson(ctx, portal.ID, meta)
	if err != nil {
		return nil, err
	}
	return c.personChatInfo(p, cmp.Or(meta.CardID, p.CardID)), nil
}

// portalPerson is the person a person room is with: its card, else its
// first address.
func (c *EmailClient) portalPerson(ctx context.Context, portalID networkid.PortalID, meta *PortalMetadata) (*person, error) {
	if self := c.selfAddress(portalID); self != "" {
		return c.selfPerson(self), nil
	}
	if card := c.dir.card(meta.CardID); card != nil {
		return fromCard(card), nil
	}
	rows, err := c.store.addresses(ctx, portalID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		if a := addressFromUserID(networkid.UserID(portalID)); a != "" {
			return c.dir.personFor(a, ""), nil
		}
		return nil, fmt.Errorf("person room %s has no addresses", portalID)
	}
	p := c.dir.personFor(rows[0].Address, "")
	if p.CardID == "" {
		p.Emails = nil
		for _, r := range rows {
			p.Emails = append(p.Emails, r.Address)
		}
	}
	return p, nil
}

// personFromKey turns a person key back into a person.
func (c *EmailClient) personFromKey(key string) *person {
	if id, ok := strings.CutPrefix(key, portalPrefixCard); ok {
		if card := c.dir.card(id); card != nil {
			return fromCard(card)
		}
		return &person{Key: key, CardID: id}
	}
	return c.dir.personFor(strings.TrimPrefix(key, portalPrefixAddr), "")
}

func (c *EmailClient) selfMember() bridgev2.ChatMember {
	return bridgev2.ChatMember{
		EventSender: bridgev2.EventSender{IsFromMe: true, SenderLogin: c.UserLogin.ID, Sender: c.GetUserID()},
		Membership:  event.MembershipJoin,
	}
}

// userLocal applies default_notifications (ruling 16). bridgev2 mutes only
// when it creates the room (mute_only_on_create), through double puppeting,
// as a room push rule with no actions: mentions still notify.
func (c *EmailClient) userLocal() *bridgev2.UserLocalPortalInfo {
	if c.Main.Config.DefaultNotifications != NotificationsQuiet {
		return nil
	}
	return &bridgev2.UserLocalPortalInfo{MutedUntil: ptr.Ptr(event.MutedForever)}
}

// personChatInfo describes a person room. In a note-to-self room the other
// party is the ghost of the user's own address, which can be the very id
// GetUserID names, so the user's entry there carries no remote id: bridgev2
// still seats the user through double puppeting (or an invite), and the
// ghost keeps its own entry.
func (c *EmailClient) personChatInfo(p *person, cardID string) *bridgev2.ChatInfo {
	ghostID := makeUserID(p.primary())
	me := c.selfMember()
	if c.isSelf(p) {
		me.Sender = ""
	}
	info := &bridgev2.ChatInfo{
		Type: ptr.Ptr(database.RoomTypeDM),
		Members: &bridgev2.ChatMemberList{
			IsFull:           true,
			TotalMemberCount: 2,
			OtherUserID:      ghostID,
			MemberMap: bridgev2.ChatMemberMap{
				me.Sender: me,
				ghostID: {
					EventSender: bridgev2.EventSender{Sender: ghostID},
					Membership:  event.MembershipJoin,
				},
			},
		},
		CanBackfill: true,
		UserLocal:   c.userLocal(),
	}
	info.ExtraUpdates = func(ctx context.Context, portal *bridgev2.Portal) bool {
		meta := portal.Metadata.(*PortalMetadata)
		changed := false
		if meta.Kind != portalKindPerson {
			meta.Kind = portalKindPerson
			changed = true
		}
		if meta.CardID != cardID {
			meta.CardID = cardID
			changed = true
		}
		return changed
	}
	return info
}

// groupChatInfo describes a group room (ruling 9): the user and everyone on
// To and CC, named after them. The stored keys are read as the directory
// names the people now (currentPeople), so each person appears once, under
// their address's owning card.
func (c *EmailClient) groupChatInfo(people []string) *bridgev2.ChatInfo {
	people = c.currentPeople(people)
	members := bridgev2.ChatMemberMap{c.GetUserID(): c.selfMember()}
	var names []string
	for _, key := range people {
		p := c.personFromKey(key)
		if p.primary() == "" {
			continue
		}
		ghostID := makeUserID(p.primary())
		members[ghostID] = bridgev2.ChatMember{
			EventSender: bridgev2.EventSender{Sender: ghostID},
			Membership:  event.MembershipJoin,
		}
		names = append(names, shortName(p))
	}
	slices.Sort(names)
	sortedPeople := people
	info := &bridgev2.ChatInfo{
		Type: ptr.Ptr(database.RoomTypeGroupDM),
		Name: ptr.Ptr(joinNames(names)),
		Members: &bridgev2.ChatMemberList{
			IsFull:           true,
			TotalMemberCount: len(members),
			MemberMap:        members,
		},
		CanBackfill: true,
		UserLocal:   c.userLocal(),
	}
	info.ExtraUpdates = func(ctx context.Context, portal *bridgev2.Portal) bool {
		meta := portal.Metadata.(*PortalMetadata)
		if meta.Kind == portalKindGroup && slices.Equal(meta.People, sortedPeople) {
			return false
		}
		meta.Kind = portalKindGroup
		meta.People = sortedPeople
		return true
	}
	return info
}

// shortName is a person's first name for a group name, else their address.
func shortName(p *person) string {
	if p.Name != "" {
		if first, _, _ := strings.Cut(strings.TrimSpace(p.Name), " "); first != "" {
			return first
		}
	}
	return p.primary()
}

// joinNames writes "A", "A and B", or "A, B and C".
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
