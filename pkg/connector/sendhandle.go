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

// The send-handle contract (Seam's picker for which of the user's addresses
// a chat sends from), mirroring the iMessage bridge's v1 shape so one
// client picker serves both. Documented in docs/design.md, "Client contract".
// Fastmail adds available_patterns: wildcard identities (*@domain), from
// which any address at the domain can send.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
)

var handlesStateType = event.Type{Type: "net.graysons.fastmail.handles", Class: event.StateEventType}

// Who made the room's choice: a client through this API or a command, or
// the user sending from another identity in Fastmail itself.
const (
	chosenByClient   = "client"
	chosenByFastmail = "fastmail"
)

type handlesView struct {
	SendFrom          *string  `json:"send_from"`
	Reason            string   `json:"reason"`
	ChosenBy          *string  `json:"chosen_by"`
	Addressed         *string  `json:"addressed"`
	TheirAddress      *string  `json:"their_address"`
	Available         []string `json:"available"`
	AvailablePatterns []string `json:"available_patterns"`
	Changeable        bool     `json:"changeable"`
}

func uriOrNil(address string) *string {
	if address == "" {
		return nil
	}
	uri := mailtoURI(address)
	return &uri
}

// handlesFor builds the contract's content for a room.
func (c *EmailClient) handlesFor(ctx context.Context, portal *bridgev2.Portal) (*handlesView, error) {
	pm := portal.Metadata.(*PortalMetadata)
	ids := c.getIdentities()
	view := &handlesView{Reason: reasonDefault, Available: []string{}, AvailablePatterns: []string{}, Changeable: true}
	for _, ident := range ids {
		if strings.Contains(ident.Email, "*") {
			view.AvailablePatterns = append(view.AvailablePatterns, "mailto:"+strings.ToLower(ident.Email))
		} else {
			view.Available = append(view.Available, mailtoURI(ident.Email))
		}
	}
	_, from := c.sendingIdentity(pm)
	view.SendFrom = uriOrNil(from)
	switch {
	case pm.Chosen != "" && identityFor(ids, pm.Chosen) != nil:
		view.Reason = reasonChosen
		by := pm.ChosenBy
		if by == "" {
			by = chosenByClient
		}
		view.ChosenBy = &by
	case pm.Addressed != "" && identityFor(ids, pm.Addressed) != nil:
		view.Reason = reasonAddressed
	}
	view.Addressed = uriOrNil(pm.Addressed)
	if pm.Kind != portalKindGroup && !isGroupPortal(portal.ID) {
		their := pm.TheirLast
		if their == "" {
			rows, err := c.store.addresses(ctx, portal.ID)
			if err != nil {
				return nil, err
			}
			if len(rows) > 0 {
				their = rows[0].Address
			}
		}
		view.TheirAddress = uriOrNil(their)
	}
	return view, nil
}

// publishHandles sends the room's handles state event when its content
// changed since the last one.
func (c *EmailClient) publishHandles(ctx context.Context, portal *bridgev2.Portal) {
	if portal == nil || portal.MXID == "" || len(c.getIdentities()) == 0 {
		return
	}
	view, err := c.handlesFor(ctx, portal)
	if err != nil {
		return
	}
	content, err := json.Marshal(view)
	pm := portal.Metadata.(*PortalMetadata)
	if err != nil || string(content) == pm.PublishedHandles {
		return
	}
	if err = c.out.state(ctx, portal.MXID, handlesStateType, content); err != nil {
		c.UserLogin.Log.Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to publish the room's send handles")
		return
	}
	pm.PublishedHandles = string(content)
	c.savePortal(ctx, portal)
}

// chooseSendFrom records the address a room sends from ("" clears it).
func (c *EmailClient) chooseSendFrom(ctx context.Context, portal *bridgev2.Portal, address, by string) {
	pm := portal.Metadata.(*PortalMetadata)
	pm.Chosen = address
	pm.ChosenBy = by
	if address == "" {
		pm.ChosenBy = ""
	}
	c.savePortal(ctx, portal)
	c.publishRoomState(ctx, portal)
}

// sendableAddress accepts a mailto: URI or address the account can send
// from: an identity's own address, or any address at a wildcard identity's
// domain, but not the wildcard itself.
func (c *EmailClient) sendableAddress(uri string) string {
	address := addressFromURI(uri)
	if address == "" || strings.Contains(address, "*") || identityFor(c.getIdentities(), address) == nil {
		return ""
	}
	return address
}

// serveSendHandle handles GET and PUT /v3/send_handle/{roomID} for a room
// already resolved to its client.
func (c *EmailClient) serveSendHandle(w http.ResponseWriter, r *http.Request, portal *bridgev2.Portal) {
	ctx := r.Context()
	if len(c.getIdentities()) == 0 {
		errIDNotReady.Write(w)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var req struct {
			SendFrom *string `json:"send_from"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			errIDBadJSON.Write(w)
			return
		}
		address := ""
		if req.SendFrom != nil {
			if address = c.sendableAddress(*req.SendFrom); address == "" {
				errIDNotYours.Write(w)
				return
			}
		}
		c.chooseSendFrom(ctx, portal, address, chosenByClient)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	view, err := c.handlesFor(ctx, portal)
	if err != nil {
		mautrix.MUnknown.WithMessage(err.Error()).Write(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(view)
}
