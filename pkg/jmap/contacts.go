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

package jmap

import (
	"context"
	"errors"
	"sort"
	"strings"
)

var contactsUsing = []string{CapCore, CapContacts}

// Card is the part of a JSContact card (RFC 9553, served by RFC 9610's
// ContactCard methods) the bridge uses.
type Card struct {
	ID             string               `json:"id"`
	UID            string               `json:"uid,omitempty"`
	Kind           string               `json:"kind,omitempty"`
	AddressBookIDs map[string]bool      `json:"addressBookIds,omitempty"`
	Name           *CardName            `json:"name,omitempty"`
	Emails         map[string]CardEmail `json:"emails,omitempty"`
	Phones         map[string]CardPhone `json:"phones,omitempty"`
	Media          map[string]CardMedia `json:"media,omitempty"`
	// Members of a group card (kind "group"), keyed by the member cards'
	// uid.
	Members map[string]bool `json:"members,omitempty"`
}

type CardName struct {
	Full       string              `json:"full,omitempty"`
	Components []CardNameComponent `json:"components,omitempty"`
}

type CardNameComponent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type CardEmail struct {
	Address string `json:"address"`
	Pref    int    `json:"pref,omitempty"`
}

type CardPhone struct {
	Number string `json:"number"`
	Pref   int    `json:"pref,omitempty"`
}

type CardMedia struct {
	Kind      string `json:"kind"`
	URI       string `json:"uri,omitempty"`
	BlobID    string `json:"blobId,omitempty"`
	MediaType string `json:"mediaType,omitempty"`
	Pref      int    `json:"pref,omitempty"`
}

// prefKeys orders map keys by pref (1 is most preferred, unset is last), then
// by key so the order is stable.
func prefKeys[T any](m map[string]T, pref func(T) int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	rank := func(k string) int {
		if p := pref(m[k]); p > 0 {
			return p
		}
		return 1 << 20
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := rank(keys[i]), rank(keys[j])
		if ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
	return keys
}

// EmailAddresses lists the card's addresses, most preferred first, as typed.
func (c *Card) EmailAddresses() []string {
	var out []string
	for _, k := range prefKeys(c.Emails, func(e CardEmail) int { return e.Pref }) {
		if a := strings.TrimSpace(c.Emails[k].Address); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// EmailKey is the map key of address on the card, or "".
func (c *Card) EmailKey(address string) string {
	for k, e := range c.Emails {
		if strings.EqualFold(strings.TrimSpace(e.Address), address) {
			return k
		}
	}
	return ""
}

func (c *Card) PhoneNumbers() []string {
	var out []string
	for _, k := range prefKeys(c.Phones, func(p CardPhone) int { return p.Pref }) {
		if n := strings.TrimSpace(c.Phones[k].Number); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func (c *Card) FullName() string {
	if c.Name == nil {
		return ""
	}
	if c.Name.Full != "" {
		return c.Name.Full
	}
	var parts []string
	for _, comp := range c.Name.Components {
		if comp.Kind != "separator" && comp.Value != "" {
			parts = append(parts, comp.Value)
		}
	}
	return strings.Join(parts, " ")
}

// PhotoURI is the most preferred photo's URI ("data:" or https), or "".
func (c *Card) PhotoURI() string {
	for _, k := range prefKeys(c.Media, func(m CardMedia) int { return m.Pref }) {
		if m := c.Media[k]; m.Kind == "photo" && m.URI != "" {
			return m.URI
		}
	}
	return ""
}

// PhotoBlob is the most preferred photo stored as a blob, or empty.
func (c *Card) PhotoBlob() (blobID, mediaType string) {
	for _, k := range prefKeys(c.Media, func(m CardMedia) int { return m.Pref }) {
		if m := c.Media[k]; m.Kind == "photo" && m.BlobID != "" {
			return m.BlobID, m.MediaType
		}
	}
	return "", ""
}

// GetCards fetches cards by id, or every card when ids is nil.
func (c *Client) GetCards(ctx context.Context, ids []string) ([]Card, string, error) {
	var out struct {
		State string `json:"state"`
		List  []Card `json:"list"`
	}
	args := map[string]any{"ids": nil}
	if ids != nil {
		args["ids"] = ids
	}
	if err := c.call(ctx, CapContacts, contactsUsing, "ContactCard/get", args, &out); err != nil {
		return nil, "", err
	}
	return out.List, out.State, nil
}

func (c *Client) CardChanges(ctx context.Context, since string) (*Changes, error) {
	var out Changes
	if err := c.call(ctx, CapContacts, contactsUsing, "ContactCard/changes", map[string]any{"sinceState": since}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DefaultAddressBook is the id of the address book marked isDefault, else
// the first one.
func (c *Client) DefaultAddressBook(ctx context.Context) (string, error) {
	var out struct {
		List []struct {
			ID        string `json:"id"`
			IsDefault bool   `json:"isDefault"`
		} `json:"list"`
	}
	if err := c.call(ctx, CapContacts, contactsUsing, "AddressBook/get", map[string]any{"ids": nil}, &out); err != nil {
		return "", err
	}
	for _, ab := range out.List {
		if ab.IsDefault {
			return ab.ID, nil
		}
	}
	if len(out.List) > 0 {
		return out.List[0].ID, nil
	}
	return "", errors.New("jmap: the account has no address book")
}

// CreateCard makes an individual card with a name and email addresses, the
// first one preferred.
func (c *Client) CreateCard(ctx context.Context, addressBookID, name string, addresses []string) (string, error) {
	emails := map[string]any{}
	for i, a := range addresses {
		e := map[string]any{"@type": "EmailAddress", "address": a}
		if i == 0 {
			e["pref"] = 1
		}
		emails[emailKey(i)] = e
	}
	card := map[string]any{
		"@type":          "Card",
		"version":        "1.0",
		"kind":           "individual",
		"addressBookIds": map[string]bool{addressBookID: true},
		"emails":         emails,
	}
	if name != "" {
		card["name"] = map[string]any{"@type": "Name", "full": name}
	}
	var out struct {
		Created    map[string]Card      `json:"created"`
		NotCreated map[string]*SetError `json:"notCreated"`
	}
	if err := c.call(ctx, CapContacts, contactsUsing, "ContactCard/set", map[string]any{"create": map[string]any{"new": card}}, &out); err != nil {
		return "", err
	}
	if se := out.NotCreated["new"]; se != nil {
		return "", se
	}
	if out.Created["new"].ID == "" {
		return "", errors.New("jmap: ContactCard/set created nothing")
	}
	return out.Created["new"].ID, nil
}

func emailKey(i int) string {
	return "bridge" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
}

// UpdateCard applies a patch to one card.
func (c *Client) UpdateCard(ctx context.Context, id string, patch PatchObject) error {
	var out struct {
		NotUpdated map[string]*SetError `json:"notUpdated"`
	}
	if err := c.call(ctx, CapContacts, contactsUsing, "ContactCard/set", map[string]any{"update": map[string]any{id: patch}}, &out); err != nil {
		return err
	}
	if se := out.NotUpdated[id]; se != nil {
		return se
	}
	return nil
}
