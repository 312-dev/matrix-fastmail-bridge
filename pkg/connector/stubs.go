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

// Placeholders for the parts built in later steps (see STATUS.md).

import (
	"context"

	"maunium.net/go/mautrix/bridgev2"
)

func (ec *EmailConnector) registerProvisioning()   {}
func (ec *EmailConnector) registerMatrixHandlers() {}

func (c *EmailClient) handleUpdated(ctx context.Context, ids []string) error           { return nil }
func (c *EmailClient) handleDestroyed(ctx context.Context, ids []string) error         { return nil }
func (c *EmailClient) publishIdentifiers(ctx context.Context, portal *bridgev2.Portal) {}
