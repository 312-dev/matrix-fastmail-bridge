package connector

import (
	"context"
	"fmt"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
)

var generalCaps = &bridgev2.NetworkGeneralCapabilities{
	DisappearingMessages: false,
	AggressiveUpdateInfo: false,
	Provisioning: bridgev2.ProvisioningCapabilities{
		ResolveIdentifier: bridgev2.ResolveIdentifierCapabilities{
			CreateDM:    true,
			LookupEmail: true,
			// Phone numbers resolve only through a contact card that has
			// both the number and an address.
			LookupPhone: true,
			ContactList: true,
			Search:      true,
		},
	},
}

func (ec *EmailConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return generalCaps
}

func (ec *EmailConnector) GetBridgeInfoVersion() (info, caps int) {
	return 1, 1
}

var allFormatting = event.FormattingFeatureMap{
	event.FmtBold:           event.CapLevelFullySupported,
	event.FmtItalic:         event.CapLevelFullySupported,
	event.FmtUnderline:      event.CapLevelFullySupported,
	event.FmtStrikethrough:  event.CapLevelFullySupported,
	event.FmtInlineCode:     event.CapLevelFullySupported,
	event.FmtCodeBlock:      event.CapLevelFullySupported,
	event.FmtBlockquote:     event.CapLevelFullySupported,
	event.FmtInlineLink:     event.CapLevelFullySupported,
	event.FmtUnorderedList:  event.CapLevelFullySupported,
	event.FmtOrderedList:    event.CapLevelFullySupported,
	event.FmtListStart:      event.CapLevelFullySupported,
	event.FmtHorizontalLine: event.CapLevelFullySupported,
	event.FmtHeaders:        event.CapLevelFullySupported,
	event.FmtSuperscript:    event.CapLevelFullySupported,
	event.FmtSubscript:      event.CapLevelFullySupported,
	event.FmtTable:          event.CapLevelFullySupported,
	event.FmtUserLink:       event.CapLevelPartialSupport,
	event.FmtRoomLink:       event.CapLevelPartialSupport,
	event.FmtEventLink:      event.CapLevelPartialSupport,
}

// roomFeatures describes an email room to clients. Edits (ruling 21): an
// email cannot change once Fastmail has it, so edits are declared only when
// messages wait in the cooldown (send_delay_seconds above 0, where an edit
// changes the waiting email) or when send_corrections turns them into a
// "Correction:" reply. Edits to sent mail are otherwise refused by
// HandleMatrixEdit with an error notice. Room features cannot say "editable
// only while waiting"; a client tells waiting from sent by the room's
// net.graysons.email.pending state event and the delivery receipt.
func (ec *EmailConnector) roomFeatures() *event.RoomFeatures {
	edit := event.CapLevelRejected
	if ec.Config.SendDelaySeconds > 0 || ec.Config.SendCorrections {
		edit = event.CapLevelPartialSupport
	}
	del := event.CapLevelFullySupported
	if !ec.Config.SyncDeletes {
		// Only a message still waiting to be sent can be deleted for real.
		del = event.CapLevelPartialSupport
	}
	maxSize := ec.maxAttachmentSize()
	file := &event.FileFeatures{
		MimeTypes: map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelFullySupported},
		Caption:   event.CapLevelFullySupported,
		MaxSize:   maxSize,
	}
	return &event.RoomFeatures{
		ID:         fmt.Sprintf("net.graysons.fastmail.capabilities.2026_12_05+edit%d+del%d+max%d", edit, del, maxSize),
		Formatting: allFormatting,
		File: event.FileFeatureMap{
			event.MsgImage: file,
			event.MsgFile:  file,
			event.MsgVideo: file,
			event.MsgAudio: file,
		},
		Reply:  event.CapLevelFullySupported,
		Thread: event.CapLevelUnsupported,
		Edit:   edit,
		Delete: del,
		// Reactions stay in Matrix (ruling 20): accepted, never sent.
		Reaction:     event.CapLevelPartialSupport,
		ReadReceipts: ec.Config.SyncReadState,
	}
}

func (c *EmailClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	return c.Main.roomFeatures()
}
