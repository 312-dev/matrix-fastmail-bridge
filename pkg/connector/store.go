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
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

// The bridge's own tables, next to bridgev2's in the same database.
//
// email_address: which person room each address belongs to (ruling 1). An
// address is in at most one person room per login. source is card (on the
// person's contact card), added (added through the bridge, and written to
// the card) or seen (the room's bare address, with no card).
//
// email_group: group rooms by the set of people in them (ruling 9). A room
// keeps a row for every set it has had, so a thread whose CC list grew still
// finds it; its newest row (highest rowid) holds its current people.
//
// email_room: the one room each email is bridged into. Routing depends on
// what rooms and threads exist, so the same email can route differently
// later; the first room to take it keeps it.
//
// email_thread: the room each email thread was bridged into, so later mail
// in the thread follows it there.
//
// email_copy: the one email bridged for each Message-ID of a note to self.
// Mail the user sends to their own address can be kept twice, the copy in
// Sent and the copy delivered to the inbox; only the first copy seen is
// bridged.

const (
	sourceCard  = "card"
	sourceAdded = "added"
	sourceSeen  = "seen"
)

func ensureSchema(ctx context.Context, db *dbutil.Database) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS email_address (
			login_id TEXT NOT NULL,
			address TEXT NOT NULL,
			portal_id TEXT NOT NULL,
			source TEXT NOT NULL,
			PRIMARY KEY (login_id, address)
		)`,
		`CREATE INDEX IF NOT EXISTS email_address_portal_idx ON email_address (login_id, portal_id)`,
		`CREATE TABLE IF NOT EXISTS email_group (
			login_id TEXT NOT NULL,
			group_key TEXT NOT NULL,
			portal_id TEXT NOT NULL,
			people TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (login_id, group_key)
		)`,
		`CREATE TABLE IF NOT EXISTS email_room (
			login_id TEXT NOT NULL,
			email_id TEXT NOT NULL,
			portal_id TEXT NOT NULL,
			PRIMARY KEY (login_id, email_id)
		)`,
		`CREATE TABLE IF NOT EXISTS email_thread (
			login_id TEXT NOT NULL,
			thread_id TEXT NOT NULL,
			portal_id TEXT NOT NULL,
			PRIMARY KEY (login_id, thread_id)
		)`,
		`CREATE TABLE IF NOT EXISTS email_copy (
			login_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			email_id TEXT NOT NULL,
			PRIMARY KEY (login_id, message_id)
		)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			return fmt.Errorf("failed to create email bridge tables: %w", err)
		}
	}
	return nil
}

type store struct {
	db      *dbutil.Database
	loginID string
}

type addressRow struct {
	Address string
	Portal  networkid.PortalID
	Source  string
}

// portalForAddress is the person room address belongs to, or "".
func (s *store) portalForAddress(ctx context.Context, address string) (networkid.PortalID, error) {
	var portal string
	err := s.db.QueryRow(ctx, `SELECT portal_id FROM email_address WHERE login_id=$1 AND address=$2`,
		s.loginID, normalizeAddress(address)).Scan(&portal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return networkid.PortalID(portal), err
}

// addresses lists a person room's addresses in the order they were added.
func (s *store) addresses(ctx context.Context, portal networkid.PortalID) ([]addressRow, error) {
	rows, err := s.db.Query(ctx, `SELECT address, source FROM email_address WHERE login_id=$1 AND portal_id=$2 ORDER BY rowid`,
		s.loginID, string(portal))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []addressRow
	for rows.Next() {
		r := addressRow{Portal: portal}
		if err = rows.Scan(&r.Address, &r.Source); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

var errAddressTaken = errors.New("address belongs to another chat")

// putAddress adds address to portal, or updates its source when it is
// already there. An address in another room is refused with errAddressTaken.
func (s *store) putAddress(ctx context.Context, portal networkid.PortalID, address, source string) error {
	address = normalizeAddress(address)
	if address == "" {
		return errors.New("not an email address")
	}
	current, err := s.portalForAddress(ctx, address)
	if err != nil {
		return err
	}
	if current != "" && current != portal {
		return errAddressTaken
	}
	if current == portal {
		_, err = s.db.Exec(ctx, `UPDATE email_address SET source=$4 WHERE login_id=$1 AND address=$2 AND portal_id=$3`,
			s.loginID, address, string(portal), source)
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO email_address (login_id, address, portal_id, source) VALUES ($1, $2, $3, $4)`,
		s.loginID, address, string(portal), source)
	return err
}

func (s *store) deleteAddress(ctx context.Context, portal networkid.PortalID, address string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM email_address WHERE login_id=$1 AND portal_id=$2 AND address=$3`,
		s.loginID, string(portal), normalizeAddress(address))
	return err
}

func (s *store) deletePortal(ctx context.Context, portal networkid.PortalID) error {
	for _, table := range []string{"email_address", "email_group", "email_thread"} {
		if _, err := s.db.Exec(ctx, `DELETE FROM `+table+` WHERE login_id=$1 AND portal_id=$2`, s.loginID, string(portal)); err != nil {
			return err
		}
	}
	return nil
}

// personPortals lists the rooms that have addresses: every person room.
func (s *store) personPortals(ctx context.Context) ([]networkid.PortalID, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT portal_id FROM email_address WHERE login_id=$1 ORDER BY portal_id`, s.loginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []networkid.PortalID
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, networkid.PortalID(id))
	}
	return out, rows.Err()
}

func (s *store) portalForGroup(ctx context.Context, key string) (networkid.PortalID, error) {
	var portal string
	err := s.db.QueryRow(ctx, `SELECT portal_id FROM email_group WHERE login_id=$1 AND group_key=$2`, s.loginID, key).Scan(&portal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return networkid.PortalID(portal), err
}

// putGroup records that people (person keys) map to portal. The newest row
// of a portal holds its current people, so a set recorded before is
// deleted and inserted again rather than updated in place, which would
// keep its old rowid behind newer rows of the same room.
func (s *store) putGroup(ctx context.Context, portal networkid.PortalID, people []string) error {
	key := groupKey(people)
	return s.db.DoTxn(ctx, nil, func(ctx context.Context) error {
		if _, err := s.db.Exec(ctx, `DELETE FROM email_group WHERE login_id=$1 AND group_key=$2`, s.loginID, key); err != nil {
			return err
		}
		_, err := s.db.Exec(ctx, `INSERT INTO email_group (login_id, group_key, portal_id, people) VALUES ($1, $2, $3, $4)`,
			s.loginID, key, string(portal), strings.Join(people, "\n"))
		return err
	})
}

// groupPeople is the current set of people in a group room.
func (s *store) groupPeople(ctx context.Context, portal networkid.PortalID) ([]string, error) {
	var people string
	err := s.db.QueryRow(ctx, `SELECT people FROM email_group WHERE login_id=$1 AND portal_id=$2 ORDER BY rowid DESC LIMIT 1`,
		s.loginID, string(portal)).Scan(&people)
	if errors.Is(err, sql.ErrNoRows) || people == "" {
		return nil, nil
	}
	return strings.Split(people, "\n"), err
}

func (s *store) portalForThread(ctx context.Context, threadID string) (networkid.PortalID, error) {
	var portal string
	err := s.db.QueryRow(ctx, `SELECT portal_id FROM email_thread WHERE login_id=$1 AND thread_id=$2`, s.loginID, threadID).Scan(&portal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return networkid.PortalID(portal), err
}

func (s *store) putThread(ctx context.Context, threadID string, portal networkid.PortalID) error {
	if threadID == "" {
		return nil
	}
	_, err := s.db.Exec(ctx, `INSERT INTO email_thread (login_id, thread_id, portal_id) VALUES ($1, $2, $3)
		ON CONFLICT (login_id, thread_id) DO NOTHING`, s.loginID, threadID, string(portal))
	return err
}

// claimEmail records portal as the email's room unless it already has one,
// and reports whether portal is (now) its room.
func (s *store) claimEmail(ctx context.Context, emailID string, portal networkid.PortalID) (bool, error) {
	_, err := s.db.Exec(ctx, `INSERT INTO email_room (login_id, email_id, portal_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		s.loginID, emailID, string(portal))
	if err != nil {
		return false, err
	}
	var owner string
	err = s.db.QueryRow(ctx, `SELECT portal_id FROM email_room WHERE login_id=$1 AND email_id=$2`, s.loginID, emailID).Scan(&owner)
	return owner == string(portal), err
}

// emailRoom is the room an email has been claimed for, or "".
func (s *store) emailRoom(ctx context.Context, emailID string) (networkid.PortalID, error) {
	var owner string
	err := s.db.QueryRow(ctx, `SELECT portal_id FROM email_room WHERE login_id=$1 AND email_id=$2`, s.loginID, emailID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return networkid.PortalID(owner), err
}

// claimCopy records emailID as the bridged copy of the email with this
// Message-ID unless another copy already is, and reports whether emailID
// is (now) that copy.
func (s *store) claimCopy(ctx context.Context, messageID, emailID string) (bool, error) {
	_, err := s.db.Exec(ctx, `INSERT INTO email_copy (login_id, message_id, email_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		s.loginID, messageID, emailID)
	if err != nil {
		return false, err
	}
	var owner string
	err = s.db.QueryRow(ctx, `SELECT email_id FROM email_copy WHERE login_id=$1 AND message_id=$2`, s.loginID, messageID).Scan(&owner)
	return owner == emailID, err
}

// forgetEmail drops an email's room and note-to-self copy records, for an
// email taken out of its room.
func (s *store) forgetEmail(ctx context.Context, emailID string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM email_room WHERE login_id=$1 AND email_id=$2`, s.loginID, emailID); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM email_copy WHERE login_id=$1 AND email_id=$2`, s.loginID, emailID)
	return err
}

// forgetThread drops a thread's room record if it is portal.
func (s *store) forgetThread(ctx context.Context, threadID string, portal networkid.PortalID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM email_thread WHERE login_id=$1 AND thread_id=$2 AND portal_id=$3`, s.loginID, threadID, string(portal))
	return err
}
