package connector

// Starting chats (ruling 2). People are added only by starting them from a
// client: GET /v3/contacts and /v3/search list contact cards, and
// POST /v3/create_dm/{identifier} (or the start-chat command) creates the
// person's room, which then backfills. Mail from anyone never started stays
// in Fastmail.

import (
	"context"
	"errors"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

var (
	_ bridgev2.IdentifierResolvingNetworkAPI          = (*EmailClient)(nil)
	_ bridgev2.ContactListingNetworkAPI               = (*EmailClient)(nil)
	_ bridgev2.UserSearchingNetworkAPI                = (*EmailClient)(nil)
	_ bridgev2.PersonalFilteringCustomizingNetworkAPI = (*EmailClient)(nil)
)

// GetContactList lists every contact card with an email address, one entry
// per person carrying all their addresses and phone numbers as identifiers.
func (c *EmailClient) GetContactList(ctx context.Context) ([]*bridgev2.ResolveIdentifierResponse, error) {
	return c.wrapPeople(ctx, c.dir.search(""))
}

// SearchUsers matches query against card names, addresses and numbers.
func (c *EmailClient) SearchUsers(ctx context.Context, query string) ([]*bridgev2.ResolveIdentifierResponse, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	people := c.dir.search(query)
	if len(people) == 0 {
		// A typed address with no card is still someone to write to.
		if p, err := c.resolvePerson(query); err == nil {
			people = append(people, p)
		}
	}
	return c.wrapPeople(ctx, people)
}

func (c *EmailClient) wrapPeople(ctx context.Context, people []*person) ([]*bridgev2.ResolveIdentifierResponse, error) {
	out := make([]*bridgev2.ResolveIdentifierResponse, 0, len(people))
	for _, p := range people {
		resp, err := c.wrapPerson(ctx, p)
		if err != nil {
			return nil, err
		}
		out = append(out, resp)
	}
	return out, nil
}

func (c *EmailClient) wrapPerson(ctx context.Context, p *person) (*bridgev2.ResolveIdentifierResponse, error) {
	userID := makeUserID(p.primary())
	ghost, err := c.Main.Bridge.GetGhostByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	resp := &bridgev2.ResolveIdentifierResponse{Ghost: ghost, UserID: userID, UserInfo: c.ghostInfo(ghost, p)}
	portalID, err := c.existingPersonPortal(ctx, p)
	if err != nil {
		return nil, err
	}
	if portalID != "" {
		portal, err := c.Main.Bridge.GetExistingPortalByKey(ctx, c.portalKey(portalID))
		if err != nil {
			return nil, err
		}
		if portal != nil && portal.MXID != "" {
			resp.Chat = &bridgev2.CreateChatResponse{PortalKey: portal.PortalKey, Portal: portal}
		}
	}
	return resp, nil
}

func (c *EmailClient) portalKey(id networkid.PortalID) networkid.PortalKey {
	return networkid.PortalKey{ID: id, Receiver: c.UserLogin.ID}
}

// ResolveIdentifier accepts an address (bare, mailto: or "Name <address>")
// or a phone number on a contact card, and with createChat makes the
// person's room.
func (c *EmailClient) ResolveIdentifier(ctx context.Context, identifier string, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	p, err := c.resolvePerson(identifier)
	if errors.Is(err, errUnknownPerson) {
		return nil, nil
	} else if err != nil {
		return nil, bridgev2.WrapRespErr(err, mautrix.MInvalidParam)
	}
	resp, err := c.wrapPerson(ctx, p)
	if err != nil || !createChat {
		return resp, err
	}
	portalID, meta, err := c.preparePersonPortal(ctx, p)
	if err != nil {
		return nil, err
	}
	portal, err := c.Main.Bridge.GetPortalByKey(ctx, c.portalKey(portalID))
	if err != nil {
		return nil, err
	}
	info := c.personChatInfo(p, meta.CardID)
	// The caller waits for the room, so its history follows it (history.go).
	c.deferHistory(info)
	resp.Chat = &bridgev2.CreateChatResponse{
		PortalKey:  portal.PortalKey,
		Portal:     portal,
		PortalInfo: info,
	}
	return resp, nil
}

// CustomizePersonalFilteringSpace names the space after the network alone.
func (c *EmailClient) CustomizePersonalFilteringSpace(req *mautrix.ReqCreateRoom) {
	req.Name = c.Main.GetName().DisplayName
}
