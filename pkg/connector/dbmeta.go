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
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// UserLoginMetadata holds the API token, the only credential. The bridge
// database must be treated accordingly.
type UserLoginMetadata struct {
	Token     string `json:"token"`
	AccountID string `json:"account_id"`
	// JMAP state strings the next /changes call starts from.
	EmailState string `json:"email_state,omitempty"`
	CardState  string `json:"card_state,omitempty"`
	// When EmailState was last advanced (unix ms), for the catch-up query
	// when Fastmail can no longer compute changes from it.
	LastSync int64 `json:"last_sync,omitempty"`
	// The set of person rooms the last group discovery pass ran for; a
	// pass runs again only when it changes.
	RoomScan string `json:"room_scan,omitempty"`
	// QuoteReplies overrides the quote_replies setting for this account;
	// nil follows the bridge's setting.
	QuoteReplies *bool `json:"quote_replies,omitempty"`
}

type GhostMetadata struct {
	CardID string `json:"card_id,omitempty"`
}

const (
	portalKindPerson = "person"
	portalKindGroup  = "group"
)

type PortalMetadata struct {
	Kind string `json:"kind"`
	// Person portals: the contact card the room follows, if any. The room's
	// addresses are in the email_address table.
	CardID string `json:"card_id,omitempty"`
	// Group portals: the people (person keys) in the room.
	People []string `json:"people,omitempty"`

	// NameMarked is set once a group room carries the generated-name
	// marker (see publishRoomState).
	NameMarked bool `json:"name_marked,omitempty"`

	// Ruling 6. Addressed is the user's address they last wrote to, Chosen
	// an address picked for the chat. TheirLast is their address they last
	// wrote from.
	Addressed string `json:"addressed,omitempty"`
	Chosen    string `json:"chosen,omitempty"`
	// ChosenBy says who set Chosen: "client" or "fastmail" (a send from
	// another identity in Fastmail itself).
	ChosenBy  string `json:"chosen_by,omitempty"`
	TheirLast string `json:"their_last,omitempty"`

	// Subject set with the subject command for the next email that has none.
	NextSubject string `json:"next_subject,omitempty"`

	// The identifiers state event content last sent to the room.
	Published string `json:"published,omitempty"`
	// The handles state event content last sent to the room.
	PublishedHandles string `json:"published_handles,omitempty"`
	// The capabilities state event content last sent to the room.
	PublishedCapabilities string `json:"published_capabilities,omitempty"`

	// HistoryPending marks a room created for a user who is waiting on it
	// (create_dm) whose first history has not been sent yet (see
	// history.go).
	HistoryPending bool `json:"history_pending,omitempty"`
}

// MessageMetadata is kept on the first part of every bridged email, and on
// each part of an outgoing one.
type MessageMetadata struct {
	ThreadID   string   `json:"thread_id,omitempty"`
	MessageID  string   `json:"message_id,omitempty"` // Message-ID header, no brackets
	References []string `json:"references,omitempty"`
	Subject    string   `json:"subject,omitempty"`
	From       string   `json:"from,omitempty"`
	To         []string `json:"to,omitempty"`
	CC         []string `json:"cc,omitempty"`
	FromMe     bool     `json:"from_me,omitempty"`

	// Last known Fastmail state, so updates that change nothing are ignored.
	Seen    bool `json:"seen,omitempty"`
	Flagged bool `json:"flagged,omitempty"`
	Trashed bool `json:"trashed,omitempty"`

	// Set on the parts of an email that is still waiting to be sent.
	Pending *PendingPart `json:"pending,omitempty"`
}

// PendingPart is one Matrix message held in the cooldown (ruling 5a), with
// enough to rebuild the email after a restart.
type PendingPart struct {
	MsgType  event.MessageType        `json:"msgtype"`
	Text     string                   `json:"text,omitempty"`
	HTML     string                   `json:"html,omitempty"`
	FileURL  id.ContentURIString      `json:"file_url,omitempty"`
	File     *event.EncryptedFileInfo `json:"file,omitempty"`
	FileName string                   `json:"file_name,omitempty"`
	MimeType string                   `json:"mime_type,omitempty"`
	// Subject is the namespaced subject key on the message, starting a new
	// thread (ruling 8).
	Subject string `json:"subject,omitempty"`
	// ReplyTo is the email a Matrix reply answers (ruling 5).
	ReplyTo string `json:"reply_to,omitempty"`
	// Reactions are the bot's ⏳, 📤 and ❌ on the message, set on the
	// newest message of a waiting email only.
	Reactions []id.EventID `json:"reactions,omitempty"`
	// Reaction is a lone ⏳ recorded on rows saved before the 📤 and ❌
	// controls; restore removes it.
	Reaction id.EventID `json:"reaction,omitempty"`
	Sender   id.UserID  `json:"sender"`
	// Forward is an address (or person) the replied-to email is forwarded to.
	Forward string `json:"forward,omitempty"`
}
