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

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// MailAPI is everything the connector asks of Fastmail. *jmap.Client
// implements it; tests use a fake.
type MailAPI interface {
	Session(ctx context.Context) (*jmap.Session, error)

	QueryEmails(ctx context.Context, q jmap.EmailQuery) (*jmap.QueryResult, error)
	GetEmails(ctx context.Context, ids []string, properties []string, bodyValues bool) ([]jmap.Email, []string, string, error)
	EmailState(ctx context.Context) (string, error)
	EmailChanges(ctx context.Context, since string, maxChanges int) (*jmap.Changes, error)
	GetThreads(ctx context.Context, ids []string) ([]jmap.Thread, error)
	Mailboxes(ctx context.Context) ([]jmap.Mailbox, error)
	Identities(ctx context.Context) ([]jmap.Identity, error)
	UpdateEmails(ctx context.Context, update map[string]jmap.PatchObject) (map[string]*jmap.SetError, error)
	SendEmail(ctx context.Context, d *jmap.Draft) (*jmap.SendResult, error)

	Upload(ctx context.Context, data []byte, contentType string) (string, error)
	Download(ctx context.Context, blobID, contentType, name string) ([]byte, error)

	GetCards(ctx context.Context, ids []string) ([]jmap.Card, string, error)
	CardChanges(ctx context.Context, since string) (*jmap.Changes, error)
	DefaultAddressBook(ctx context.Context) (string, error)
	CreateCard(ctx context.Context, addressBookID, name string, addresses []string) (string, error)
	UpdateCard(ctx context.Context, id string, patch jmap.PatchObject) error

	RunEventSource(ctx context.Context, types []string, pingSeconds int, onChange func(jmap.StateChange), onConnect func()) error
}

var _ MailAPI = (*jmap.Client)(nil)

// defaultMailAPI builds the real client for a token. The session URL is read
// at call time because the config is loaded after Init.
func (ec *EmailConnector) defaultMailAPI(token string) MailAPI {
	return jmap.NewClient(ec.http, ec.Config.SessionURL, token)
}
