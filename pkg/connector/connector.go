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
	"net/http"
	"sync"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
)

type EmailConnector struct {
	Bridge *bridgev2.Bridge
	Config Config
	http   *http.Client

	// newMailAPI builds the Fastmail client for a token; tests swap it.
	newMailAPI func(token string) MailAPI
	// maxFileSize is the homeserver's upload limit, set by the bridge.
	maxFileSize int64
	// ghostLock serializes ghost profile updates (see ghosts.go).
	ghostLock sync.Mutex
}

var (
	_ bridgev2.NetworkConnector        = (*EmailConnector)(nil)
	_ bridgev2.ConfigValidatingNetwork = (*EmailConnector)(nil)
	_ bridgev2.MaxFileSizeingNetwork   = (*EmailConnector)(nil)
)

func (ec *EmailConnector) Init(bridge *bridgev2.Bridge) {
	ec.Bridge = bridge
	ec.http = &http.Client{Timeout: 2 * time.Minute}
	if ec.newMailAPI == nil {
		ec.newMailAPI = ec.defaultMailAPI
	}
}

func (ec *EmailConnector) Start(ctx context.Context) error {
	if err := ensureSchema(ctx, ec.Bridge.DB.Database); err != nil {
		return err
	}
	ec.registerCommands()
	ec.registerProvisioning()
	ec.registerMatrixHandlers()
	return nil
}

func (ec *EmailConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:          "Fastmail",
		NetworkURL:           "https://www.fastmail.com",
		NetworkIcon:          "",
		NetworkID:            "fastmail",
		BeeperBridgeType:     "github.com/312-dev/matrix-fastmail-bridge",
		DefaultPort:          29340,
		DefaultCommandPrefix: "!fastmail",
	}
}

func (ec *EmailConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Ghost:     func() any { return &GhostMetadata{} },
		Message:   func() any { return &MessageMetadata{} },
		Reaction:  nil,
		UserLogin: func() any { return &UserLoginMetadata{} },
	}
}

func (ec *EmailConnector) ValidateConfig() error {
	return ec.Config.PostProcess()
}

func (ec *EmailConnector) SetMaxFileSize(maxSize int64) {
	ec.maxFileSize = maxSize
}

// maxAttachmentSize is max_attachment_mb, capped by the homeserver's limit.
func (ec *EmailConnector) maxAttachmentSize() int64 {
	limit := ec.maxFileSize
	if mb := int64(ec.Config.MaxAttachmentMB); mb > 0 && (limit <= 0 || mb*1024*1024 < limit) {
		limit = mb * 1024 * 1024
	}
	return limit
}
