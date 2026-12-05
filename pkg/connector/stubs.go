// matrix-email-bridge - A Matrix-email puppeting bridge for Fastmail.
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

// Placeholders for the parts built in later steps (see STATUS.md).

import (
	"context"
	"errors"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
)

var errNotYet = errors.New("not implemented yet")

type directory struct{}

func newDirectory() *directory                                    { return &directory{} }
func (c *EmailClient) loadCards(ctx context.Context) error        { return nil }
func (c *EmailClient) ghostIDFor(address string) networkid.UserID { return makeUserID(address) }

type pendingQueue struct{}

func newPendingQueue(c *EmailClient) *pendingQueue  { return &pendingQueue{} }
func (q *pendingQueue) restore(ctx context.Context) {}
func (q *pendingQueue) stopTimers()                 {}
func (c *EmailClient) runPush(ctx context.Context)  { <-ctx.Done() }
func (ec *EmailConnector) registerCommands()        {}
func (ec *EmailConnector) registerProvisioning()    {}
func (ec *EmailConnector) registerMatrixHandlers()  {}

func (c *EmailClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	return nil, errNotYet
}

func (c *EmailClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	return nil, errNotYet
}

func (c *EmailClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	return &event.RoomFeatures{}
}

func (c *EmailClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	return nil, errNotYet
}

func (ec *EmailConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{}
}

func (ec *EmailConnector) GetBridgeInfoVersion() (info, caps int) { return 1, 1 }
