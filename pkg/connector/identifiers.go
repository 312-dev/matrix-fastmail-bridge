package connector

// The identifiers contract (ruling 17, docs/identifiers.md): one state event
// and one provisioning endpoint, shaped the same for every bridge, that say
// which identifiers of theirs a chat holds and which of the user's it sends
// from.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

var identifiersStateType = event.Type{Type: "net.graysons.bridge.identifiers", Class: event.StateEventType}

const identifiersVersion = 1

type theirIdentifier struct {
	URI           string `json:"uri"`
	Source        string `json:"source"`
	LastWroteFrom bool   `json:"last_wrote_from"`
}

type identifiersView struct {
	Version    int               `json:"version"`
	Network    string            `json:"network"`
	Theirs     []theirIdentifier `json:"theirs"`
	SendFrom   string            `json:"send_from"`
	Reason     string            `json:"reason"`
	Available  []string          `json:"available"`
	Changeable bool              `json:"changeable"`
}

const (
	reasonChosen    = "chosen"
	reasonAddressed = "addressed"
	reasonDefault   = "default"
)

// identifiersFor builds the contract's content for a room.
func (c *EmailClient) identifiersFor(ctx context.Context, portal *bridgev2.Portal) (*identifiersView, error) {
	pm := portal.Metadata.(*PortalMetadata)
	view := &identifiersView{Version: identifiersVersion, Network: "fastmail", Theirs: []theirIdentifier{}, Available: []string{}}
	if pm.Kind == portalKindGroup {
		people := pm.People
		if len(people) == 0 {
			people, _ = c.store.groupPeople(ctx, portal.ID)
		}
		for _, key := range people {
			view.Theirs = append(view.Theirs, theirIdentifier{URI: mailtoURI(c.personFromKey(key).primary()), Source: sourceSeen})
		}
	} else {
		rows, err := c.store.addresses(ctx, portal.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			view.Theirs = append(view.Theirs, theirIdentifier{URI: mailtoURI(r.Address), Source: r.Source, LastWroteFrom: r.Address == pm.TheirLast})
		}
		// A note-to-self room is with one of the user's own addresses only;
		// like a group, it picks its sending address through send_handle.
		view.Changeable = c.selfAddress(portal.ID) == ""
	}
	for _, ident := range c.getIdentities() {
		view.Available = append(view.Available, mailtoURI(ident.Email))
	}
	_, from := c.sendingIdentity(pm)
	view.SendFrom = mailtoURI(from)
	view.Reason = reasonDefault
	ids := c.getIdentities()
	switch {
	case pm.Chosen != "" && identityFor(ids, pm.Chosen) != nil:
		view.Reason = reasonChosen
	case pm.Addressed != "" && identityFor(ids, pm.Addressed) != nil:
		view.Reason = reasonAddressed
	}
	return view, nil
}

// publishIdentifiers sends the room's identifiers state event when its
// content changed.
func (c *EmailClient) publishIdentifiers(ctx context.Context, portal *bridgev2.Portal) {
	if portal == nil || portal.MXID == "" {
		return
	}
	view, err := c.identifiersFor(ctx, portal)
	if err != nil {
		return
	}
	content, err := json.Marshal(view)
	pm := portal.Metadata.(*PortalMetadata)
	if err != nil || string(content) == pm.Published {
		return
	}
	if err = c.out.state(ctx, portal.MXID, identifiersStateType, content); err != nil {
		c.UserLogin.Log.Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to publish the room's identifiers")
		return
	}
	pm.Published = string(content)
	c.savePortal(ctx, portal)
}

func (o bridgeOutbox) state(ctx context.Context, roomID id.RoomID, evtType event.Type, content json.RawMessage) error {
	_, err := o.br().Bot.SendState(ctx, roomID, evtType, "", &event.Content{VeryRaw: content}, time.Time{})
	return err
}

var (
	errIDNotYours      = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.NOT_YOUR_ADDRESS", Err: "That address is not one of this login's addresses.", StatusCode: http.StatusBadRequest}
	errIDFixed         = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.NOT_CHANGEABLE", Err: "This chat's identifiers cannot be changed (a group or a note to self).", StatusCode: http.StatusConflict}
	errIDNoRoom        = mautrix.RespError{ErrCode: mautrix.MNotFound.ErrCode, Err: "Not a bridged room for this login.", StatusCode: http.StatusNotFound}
	errIDNotReady      = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.NOT_CONNECTED", Err: "The bridge is not connected yet.", StatusCode: http.StatusServiceUnavailable}
	errIDBadJSON       = mautrix.RespError{ErrCode: mautrix.MBadJSON.ErrCode, Err: "Expected {\"send_from\": \"<uri>\" | null} or {\"uri\": \"<uri>\"}.", StatusCode: http.StatusBadRequest}
	errIDBadIdentifier = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.BAD_IDENTIFIER", Err: "Not an identifier this network can use.", StatusCode: http.StatusBadRequest}
	errIDOwnAddress    = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.OWN_ADDRESS", Err: "That is one of your own addresses.", StatusCode: http.StatusBadRequest}
	errIDPresent       = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.ALREADY_PRESENT", Err: "The chat already has that identifier.", StatusCode: http.StatusConflict}
	errIDTaken         = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.IN_ANOTHER_CHAT", Err: "That identifier belongs to another chat.", StatusCode: http.StatusConflict}
	errIDLast          = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.LAST_IDENTIFIER", Err: "The chat's last identifier cannot be removed.", StatusCode: http.StatusConflict}
	errIDNotInChat     = mautrix.RespError{ErrCode: "NET.GRAYSONS.BRIDGE.NOT_IN_CHAT", Err: "The chat does not have that identifier.", StatusCode: http.StatusNotFound}
)

// addressFromURI accepts mailto: URIs and bare addresses.
func addressFromURI(uri string) string {
	uri = strings.TrimSpace(uri)
	if len(uri) > 7 && strings.EqualFold(uri[:7], "mailto:") {
		uri = uri[7:]
	}
	if !strings.Contains(uri, "@") || strings.ContainsAny(uri, " <>") {
		return ""
	}
	return normalizeAddress(uri)
}

// serveIdentifiers handles one provisioning request for a room already
// resolved to its client.
func (c *EmailClient) serveIdentifiers(w http.ResponseWriter, r *http.Request, portal *bridgev2.Portal) {
	ctx := r.Context()
	if len(c.getIdentities()) == 0 {
		errIDNotReady.Write(w)
		return
	}
	pm := portal.Metadata.(*PortalMetadata)
	var err error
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
		if pm.Kind == portalKindGroup || c.selfAddress(portal.ID) != "" {
			errIDFixed.Write(w)
			return
		}
		chosen := ""
		if req.SendFrom != nil {
			chosen = addressFromURI(*req.SendFrom)
			// A wildcard identity is picked by naming an address at its
			// domain, not the wildcard itself.
			if chosen == "" || strings.Contains(chosen, "*") || identityFor(c.getIdentities(), chosen) == nil {
				errIDNotYours.Write(w)
				return
			}
		}
		c.chooseSendFrom(ctx, portal, chosen, chosenByClient)
	case http.MethodPost, http.MethodDelete:
		var req struct {
			URI string `json:"uri"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.URI == "" {
			errIDBadJSON.Write(w)
			return
		}
		if pm.Kind == portalKindGroup || c.selfAddress(portal.ID) != "" {
			errIDFixed.Write(w)
			return
		}
		address := addressFromURI(req.URI)
		if address == "" {
			errIDBadIdentifier.Write(w)
			return
		}
		if r.Method == http.MethodPost {
			err = c.addTheirAddress(ctx, portal.ID, pm, address)
		} else {
			err = c.removeTheirAddress(ctx, portal.ID, pm, address)
		}
		switch {
		case errors.Is(err, errBadIdentifier):
			errIDBadIdentifier.Write(w)
		case errors.Is(err, errOwnAddress):
			errIDOwnAddress.Write(w)
		case errors.Is(err, errAlreadyPresent):
			errIDPresent.Write(w)
		case errors.Is(err, errAddressTaken):
			errIDTaken.Write(w)
		case errors.Is(err, errLastAddress):
			errIDLast.Write(w)
		case errors.Is(err, errNotInChat):
			errIDNotInChat.Write(w)
		case err != nil:
			mautrix.MUnknown.WithMessage(err.Error()).Write(w)
		}
		if err != nil {
			return
		}
		c.savePortal(ctx, portal)
		if c.Main.Bridge != nil && c.Main.Bridge.Matrix != nil {
			c.portalAddressesChanged(ctx, portal)
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Method != http.MethodGet {
		c.publishRoomState(ctx, portal)
	}
	view, err := c.identifiersFor(ctx, portal)
	if err != nil {
		mautrix.MUnknown.WithMessage(err.Error()).Write(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(view)
}

// registerProvisioning adds GET, PUT, POST and DELETE
// /v3/identifiers/{roomID}, and GET and PUT /v3/send_handle/{roomID} and
// /v3/settings, to the provisioning API, behind its usual authentication.
func (ec *EmailConnector) registerProvisioning() {
	mp, ok := ec.Bridge.Matrix.(bridgev2.MatrixConnectorWithProvisioning)
	if !ok {
		return
	}
	prov := mp.GetProvisioning()
	if prov == nil || prov.GetRouter() == nil {
		return
	}
	handler := func(serve func(*EmailClient, http.ResponseWriter, *http.Request, *bridgev2.Portal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			user := prov.GetUser(r)
			portal, err := ec.Bridge.GetPortalByMXID(r.Context(), id.RoomID(r.PathValue("roomID")))
			if err != nil || portal == nil || user == nil {
				errIDNoRoom.Write(w)
				return
			}
			var client *EmailClient
			for _, l := range user.GetUserLogins() {
				if l.ID == portal.Receiver {
					client, _ = l.Client.(*EmailClient)
				}
			}
			if _, ok := portal.Metadata.(*PortalMetadata); client == nil || !ok {
				errIDNoRoom.Write(w)
				return
			}
			serve(client, w, r, portal)
		}
	}
	for _, method := range []string{"GET", "PUT", "POST", "DELETE"} {
		prov.GetRouter().HandleFunc(method+" /v3/identifiers/{roomID}", handler((*EmailClient).serveIdentifiers))
	}
	for _, method := range []string{"GET", "PUT"} {
		prov.GetRouter().HandleFunc(method+" /v3/send_handle/{roomID}", handler((*EmailClient).serveSendHandle))
		prov.GetRouter().HandleFunc(method+" /v3/settings", func(w http.ResponseWriter, r *http.Request) {
			c := loginClient(prov.GetUser(r))
			if c == nil {
				errSettingsNoLogin.Write(w)
				return
			}
			c.serveSettings(w, r)
		})
	}
}
