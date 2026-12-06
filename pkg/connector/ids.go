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
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"sort"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

// Identifier mapping.
//
// Ghosts are people, named "mailto:<address>" after their primary address
// (the first on their contact card, else the one address). bridgev2 escapes
// that into the localpart fastmail_mailto=3a<address>, the shape Seam's merge
// suggester reads.
//
// Person portals are "card:<card id>" for someone with a Fastmail contact
// card and "mailto:<address>" for a bare address, which for one of the
// user's own addresses is that address's note-to-self room; group portals are
// "group:<hash>" of the people in them. Every portal has the login as
// Receiver: a mailbox is private to one account.
//
// Messages are JMAP email ids, which are unique and immutable within an
// account. An email is several parts: the text, each attachment, and the
// attached original. An outgoing email built from several Matrix messages
// has one part per message ("mx:<event id>"); while it waits to be sent,
// its parts are stored under "pending:<event id>".

const (
	portalPrefixCard  = "card:"
	portalPrefixAddr  = "mailto:"
	portalPrefixGroup = "group:"

	pendingIDPrefix = "pending:"

	partText     networkid.PartID = ""
	partOriginal networkid.PartID = "original"
	partNotice   networkid.PartID = "notice"
)

func makeUserLoginID(accountID string) networkid.UserLoginID {
	return networkid.UserLoginID(accountID)
}

// normalizeAddress lowercases an address and strips any display name or
// mailto: prefix. It returns "" for something that is not an address.
func normalizeAddress(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 7 && strings.EqualFold(s[:7], "mailto:") {
		s = s[7:]
	}
	if strings.ContainsAny(s, "<> ") {
		if a, err := mail.ParseAddress(s); err == nil {
			s = a.Address
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 || strings.ContainsAny(s, " <>,;") {
		return ""
	}
	return s
}

func mailtoURI(address string) string {
	return "mailto:" + normalizeAddress(address)
}

func makeUserID(address string) networkid.UserID {
	return networkid.UserID(mailtoURI(address))
}

// addressFromUserID is the address in a "mailto:" ghost id.
func addressFromUserID(id networkid.UserID) string {
	s := string(id)
	if !strings.HasPrefix(s, "mailto:") {
		return ""
	}
	return normalizeAddress(s)
}

func cardPortalID(cardID string) networkid.PortalID {
	return networkid.PortalID(portalPrefixCard + cardID)
}

func addrPortalID(address string) networkid.PortalID {
	return networkid.PortalID(portalPrefixAddr + normalizeAddress(address))
}

// personKey identifies a person: their card, else their one address.
func personKey(cardID, address string) string {
	if cardID != "" {
		return portalPrefixCard + cardID
	}
	return portalPrefixAddr + normalizeAddress(address)
}

// groupKey is the stable key for a set of people, independent of order.
func groupKey(people []string) string {
	sorted := append([]string(nil), people...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:12])
}

func groupPortalID(people []string) networkid.PortalID {
	return networkid.PortalID(portalPrefixGroup + groupKey(people))
}

func isGroupPortal(id networkid.PortalID) bool {
	return strings.HasPrefix(string(id), portalPrefixGroup)
}

func makeMessageID(emailID string) networkid.MessageID {
	return networkid.MessageID(emailID)
}

func pendingMessageID(eventID string) networkid.MessageID {
	return networkid.MessageID(pendingIDPrefix + eventID)
}

func isPendingMessageID(id networkid.MessageID) bool {
	return strings.HasPrefix(string(id), pendingIDPrefix)
}

// attachmentPartID numbers an email's attachments in order; two attachments
// can share a blob, so the blob id is not used.
func attachmentPartID(i int) networkid.PartID {
	return networkid.PartID("file:" + strconv.Itoa(i))
}

func matrixPartID(eventID string) networkid.PartID {
	return networkid.PartID("mx:" + eventID)
}
