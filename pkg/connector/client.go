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
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

const (
	EmailBadCredentials status.BridgeStateErrorCode = "email-bad-credentials"
	EmailConnectError   status.BridgeStateErrorCode = "email-connect-error"
	EmailDisconnected   status.BridgeStateErrorCode = "email-transient-disconnect"
)

func init() {
	status.BridgeStateHumanErrors.Update(status.BridgeStateErrorMap{
		EmailBadCredentials: "Fastmail rejected the API token, please log in again",
		EmailConnectError:   "Could not reach Fastmail",
		EmailDisconnected:   "Lost the push connection to Fastmail, reconnecting",
	})
}

type EmailClient struct {
	Main      *EmailConnector
	UserLogin *bridgev2.UserLogin
	API       MailAPI
	store     *store

	// Identities and mailboxes, refreshed on connect.
	accountLock sync.RWMutex
	identities  []jmap.Identity
	mailboxes   map[string]string // role -> mailbox id

	dir *directory

	stopLock sync.Mutex
	stop     context.CancelFunc
	// Serialises Email/changes runs so pushes never race each other.
	syncLock sync.Mutex

	pending *pendingQueue
	// sendLock is held while an email is submitted and its id recorded in
	// sentIDs, so the push handler never mistakes it for new mail.
	sendLock sync.Mutex
	// roomsLock keeps room creation passes (ensureRooms) one at a time.
	roomsLock sync.Mutex
	sentIDs   map[string]time.Time

	// Seams for tests: queue a remote event, persist the login, and mark a
	// sent email as bounced in its room.
	queue    func(evt bridgev2.RemoteEvent)
	uploader mediaUploader
	out      outbox
	// syncGhostFunc replaces the ghost profile update in tests.
	syncGhostFunc func(ctx context.Context, p *person)
	// existingPortalFunc replaces the bridge's portal cache in tests.
	existingPortalFunc func(ctx context.Context, row *database.Portal) *bridgev2.Portal
	saveLogin          func(ctx context.Context)
	markBounced        func(ctx context.Context, emailID, reason string)
}

var (
	_ bridgev2.NetworkAPI           = (*EmailClient)(nil)
	_ bridgev2.NetworkAPIWithUserID = (*EmailClient)(nil)
)

func (ec *EmailConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	meta := login.Metadata.(*UserLoginMetadata)
	client := ec.newClient(login, ec.newMailAPI(meta.Token))
	login.Client = client
	return nil
}

func (ec *EmailConnector) newClient(login *bridgev2.UserLogin, api MailAPI) *EmailClient {
	c := &EmailClient{
		Main:      ec,
		UserLogin: login,
		API:       api,
		mailboxes: map[string]string{},
		dir:       newDirectory(ec.Config.VIPGroup),
	}
	if ec.Bridge != nil && ec.Bridge.DB != nil {
		c.store = &store{db: ec.Bridge.DB.Database, loginID: string(login.ID)}
	}
	c.pending = newPendingQueue(c)
	c.sentIDs = map[string]time.Time{}
	c.queue = func(evt bridgev2.RemoteEvent) { login.QueueRemoteEvent(evt) }
	c.saveLogin = func(ctx context.Context) {
		if err := login.Save(ctx); err != nil {
			login.Log.Err(err).Msg("Failed to save login state")
		}
	}
	c.markBounced = c.markBouncedInRoom
	c.out = bridgeOutbox{br: func() *bridgev2.Bridge { return c.Main.Bridge }}
	return c
}

func (c *EmailClient) meta() *UserLoginMetadata {
	return c.UserLogin.Metadata.(*UserLoginMetadata)
}

// GetUserID is the user's own ghost id, named after the default identity.
func (c *EmailClient) GetUserID() networkid.UserID {
	if id := c.defaultIdentity(); id != nil {
		return makeUserID(id.Email)
	}
	return makeUserID(c.UserLogin.RemoteName)
}

func (c *EmailClient) IsLoggedIn() bool {
	return c.meta().Token != ""
}

func (c *EmailClient) IsThisUser(ctx context.Context, userID networkid.UserID) bool {
	return c.isMine(addressFromUserID(userID))
}

func (c *EmailClient) Connect(ctx context.Context) {
	if !c.IsLoggedIn() {
		c.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateBadCredentials, Error: EmailBadCredentials})
		return
	}
	c.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	if err := c.refreshAccount(ctx); err != nil {
		c.reportError(err)
		return
	}
	c.stopLock.Lock()
	if c.stop != nil {
		c.stop()
	}
	runCtx, cancel := context.WithCancel(c.UserLogin.Log.WithContext(c.Main.Bridge.BackgroundCtx))
	c.stop = cancel
	c.stopLock.Unlock()

	c.pending.restore(runCtx)
	// Queued before live mail, so history stays older than it.
	c.resumeHistory(runCtx)
	go c.sweepRoomState(runCtx)
	go c.resyncGhosts(runCtx)
	go func() {
		c.resyncGroups(runCtx)
		if err := c.ensureRooms(runCtx); err != nil {
			c.UserLogin.Log.Err(err).Msg("Failed to create rooms for VIPs and past group threads")
		}
	}()
	go c.runPush(runCtx)
}

// refreshAccount loads identities, mailbox roles and contact cards.
func (c *EmailClient) refreshAccount(ctx context.Context) error {
	ids, err := c.API.Identities(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch identities: %w", err)
	}
	mbs, err := c.API.Mailboxes(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch mailboxes: %w", err)
	}
	roles := map[string]string{}
	for _, mb := range mbs {
		if mb.Role != "" {
			roles[mb.Role] = mb.ID
		}
	}
	c.accountLock.Lock()
	c.identities = ids
	c.mailboxes = roles
	c.accountLock.Unlock()
	return c.loadCards(ctx)
}

func (c *EmailClient) reportError(err error) {
	if errors.Is(err, jmap.ErrUnauthorized) {
		c.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateBadCredentials,
			Error:      EmailBadCredentials,
			Info:       map[string]any{"go_error": err.Error()},
		})
		return
	}
	c.UserLogin.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateUnknownError,
		Error:      EmailConnectError,
		Info:       map[string]any{"go_error": err.Error()},
	})
}

func (c *EmailClient) Disconnect() {
	c.stopLock.Lock()
	defer c.stopLock.Unlock()
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
	c.pending.stopTimers()
}

// LogoutRemote drops the token. Fastmail API tokens are revoked only from
// Fastmail's settings page; there is no API for it.
func (c *EmailClient) LogoutRemote(ctx context.Context) {
	c.Disconnect()
	c.meta().Token = ""
}

// mailbox is the id of the mailbox with a role (inbox, sent, drafts, trash,
// junk), or "".
func (c *EmailClient) mailbox(role string) string {
	c.accountLock.RLock()
	defer c.accountLock.RUnlock()
	return c.mailboxes[role]
}

func (c *EmailClient) getIdentities() []jmap.Identity {
	c.accountLock.RLock()
	defer c.accountLock.RUnlock()
	return c.identities
}

// defaultIdentity is the one Fastmail will not let you delete (the account's
// own address), else the first.
func (c *EmailClient) defaultIdentity() *jmap.Identity {
	ids := c.getIdentities()
	for i := range ids {
		if !ids[i].MayDelete && !strings.HasPrefix(ids[i].Email, "*") {
			return &ids[i]
		}
	}
	for i := range ids {
		if !strings.HasPrefix(ids[i].Email, "*") {
			return &ids[i]
		}
	}
	return nil
}

// identityFor finds the identity that may send as address: an exact one, or
// a wildcard ("*@example.org") covering its domain.
func identityFor(ids []jmap.Identity, address string) *jmap.Identity {
	address = normalizeAddress(address)
	if address == "" {
		return nil
	}
	for i := range ids {
		if normalizeAddress(ids[i].Email) == address {
			return &ids[i]
		}
	}
	_, domain, _ := strings.Cut(address, "@")
	for i := range ids {
		if strings.EqualFold(ids[i].Email, "*@"+domain) {
			return &ids[i]
		}
	}
	return nil
}

// isMine reports an address the user can send as.
func (c *EmailClient) isMine(address string) bool {
	return identityFor(c.getIdentities(), address) != nil
}

// senderFor is who sent mail from address. Mail from any of the user's own
// addresses is the user's, under the login's one remote id (GetUserID), as
// for the user's sends and receipts: a remote id per address would make
// bridgev2 create, register and name a ghost for every reply alias at a
// wildcard identity's domain (16 in one live backfill, 2026-12-06).
func (c *EmailClient) senderFor(address string) bridgev2.EventSender {
	if c.isMine(address) {
		return bridgev2.EventSender{IsFromMe: true, SenderLogin: c.UserLogin.ID, Sender: c.GetUserID()}
	}
	return bridgev2.EventSender{Sender: c.ghostIDFor(address)}
}

var nowFunc = time.Now
