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
	"time"
)

var mailUsing = []string{CapCore, CapMail}

type EmailAddress struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

type BodyPart struct {
	PartID      string     `json:"partId,omitempty"`
	BlobID      string     `json:"blobId,omitempty"`
	Size        int64      `json:"size,omitempty"`
	Name        string     `json:"name,omitempty"`
	Type        string     `json:"type,omitempty"`
	Charset     string     `json:"charset,omitempty"`
	Disposition string     `json:"disposition,omitempty"`
	Cid         string     `json:"cid,omitempty"`
	SubParts    []BodyPart `json:"subParts,omitempty"`
}

type BodyValue struct {
	Value             string `json:"value"`
	IsEncodingProblem bool   `json:"isEncodingProblem,omitempty"`
	IsTruncated       bool   `json:"isTruncated,omitempty"`
}

type Email struct {
	ID         string          `json:"id"`
	BlobID     string          `json:"blobId,omitempty"`
	ThreadID   string          `json:"threadId,omitempty"`
	MailboxIDs map[string]bool `json:"mailboxIds,omitempty"`
	Keywords   map[string]bool `json:"keywords,omitempty"`
	Size       int64           `json:"size,omitempty"`
	ReceivedAt time.Time       `json:"receivedAt"`

	MessageID  []string       `json:"messageId,omitempty"`
	InReplyTo  []string       `json:"inReplyTo,omitempty"`
	References []string       `json:"references,omitempty"`
	Sender     []EmailAddress `json:"sender,omitempty"`
	From       []EmailAddress `json:"from,omitempty"`
	To         []EmailAddress `json:"to,omitempty"`
	CC         []EmailAddress `json:"cc,omitempty"`
	BCC        []EmailAddress `json:"bcc,omitempty"`
	ReplyTo    []EmailAddress `json:"replyTo,omitempty"`
	Subject    string         `json:"subject,omitempty"`
	SentAt     *time.Time     `json:"sentAt,omitempty"`
	Preview    string         `json:"preview,omitempty"`

	AutoSubmitted string `json:"header:Auto-Submitted:asText,omitempty"`
	ListID        string `json:"header:List-Id:asText,omitempty"`
	ContentType   string `json:"header:Content-Type:asText,omitempty"`
	// The real sender of mail forwarded by the addy.io alias service, which
	// rewrites From to a reply address at the alias's domain.
	AnonAddySender string `json:"header:X-AnonAddy-Original-Sender:asText,omitempty"`
	AnonAddyFrom   string `json:"header:X-AnonAddy-Original-From-Header:asText,omitempty"`

	BodyStructure *BodyPart            `json:"bodyStructure,omitempty"`
	TextBody      []BodyPart           `json:"textBody,omitempty"`
	HTMLBody      []BodyPart           `json:"htmlBody,omitempty"`
	Attachments   []BodyPart           `json:"attachments,omitempty"`
	BodyValues    map[string]BodyValue `json:"bodyValues,omitempty"`
}

// DefaultEmailProperties is everything the bridge reads when converting an
// email to a Matrix message.
var DefaultEmailProperties = []string{
	"id", "blobId", "threadId", "mailboxIds", "keywords", "size", "receivedAt",
	"messageId", "inReplyTo", "references", "sender", "from", "to", "cc", "bcc", "replyTo",
	"subject", "sentAt", "preview",
	"header:Auto-Submitted:asText", "header:List-Id:asText", "header:Content-Type:asText",
	"header:X-AnonAddy-Original-Sender:asText", "header:X-AnonAddy-Original-From-Header:asText",
	"bodyStructure", "textBody", "htmlBody", "attachments", "bodyValues",
}

// SyncEmailProperties is the cheap subset for state sync (read, flag, trash).
var SyncEmailProperties = []string{"id", "threadId", "mailboxIds", "keywords", "receivedAt"}

type Comparator struct {
	Property    string `json:"property"`
	IsAscending bool   `json:"isAscending"`
}

// EmailFilter is a FilterCondition from RFC 8621 section 4.4.1. Zero fields
// are omitted.
type EmailFilter struct {
	InMailbox          string     `json:"inMailbox,omitempty"`
	InMailboxOtherThan []string   `json:"inMailboxOtherThan,omitempty"`
	Before             *time.Time `json:"before,omitempty"`
	After              *time.Time `json:"after,omitempty"`
	HasKeyword         string     `json:"hasKeyword,omitempty"`
	NotKeyword         string     `json:"notKeyword,omitempty"`
	From               string     `json:"from,omitempty"`
	To                 string     `json:"to,omitempty"`
	CC                 string     `json:"cc,omitempty"`
	BCC                string     `json:"bcc,omitempty"`
	Header             []string   `json:"header,omitempty"`
}

type FilterOperator struct {
	Operator   string `json:"operator"`
	Conditions []any  `json:"conditions"`
}

type EmailQuery struct {
	Filter          any
	Sort            []Comparator
	Position        int
	Anchor          string
	AnchorOffset    int
	Limit           int
	CollapseThreads bool
}

type QueryResult struct {
	IDs        []string `json:"ids"`
	Position   int      `json:"position"`
	Total      int      `json:"total"`
	QueryState string   `json:"queryState"`
}

func (c *Client) QueryEmails(ctx context.Context, q EmailQuery) (*QueryResult, error) {
	args := map[string]any{"calculateTotal": true}
	if q.Filter != nil {
		args["filter"] = q.Filter
	}
	if len(q.Sort) > 0 {
		args["sort"] = q.Sort
	}
	if q.Anchor != "" {
		args["anchor"] = q.Anchor
		args["anchorOffset"] = q.AnchorOffset
	} else if q.Position != 0 {
		args["position"] = q.Position
	}
	if q.Limit > 0 {
		args["limit"] = q.Limit
	}
	if q.CollapseThreads {
		args["collapseThreads"] = true
	}
	var out QueryResult
	if err := c.call(ctx, CapMail, mailUsing, "Email/query", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetEmails fetches emails by id. A nil properties list means
// DefaultEmailProperties; bodyValues also fetches text and HTML body values.
func (c *Client) GetEmails(ctx context.Context, ids []string, properties []string, bodyValues bool) ([]Email, []string, string, error) {
	if properties == nil {
		properties = DefaultEmailProperties
	}
	if ids == nil {
		ids = []string{}
	}
	args := map[string]any{"ids": ids, "properties": properties}
	if bodyValues {
		args["fetchTextBodyValues"] = true
		args["fetchHTMLBodyValues"] = true
		args["bodyProperties"] = []string{"partId", "blobId", "size", "name", "type", "charset", "disposition", "cid", "subParts"}
	}
	var out struct {
		State    string   `json:"state"`
		List     []Email  `json:"list"`
		NotFound []string `json:"notFound"`
	}
	if err := c.call(ctx, CapMail, mailUsing, "Email/get", args, &out); err != nil {
		return nil, nil, "", err
	}
	return out.List, out.NotFound, out.State, nil
}

// EmailState is the current Email state string, without fetching any email.
func (c *Client) EmailState(ctx context.Context) (string, error) {
	_, _, state, err := c.GetEmails(ctx, []string{}, []string{"id"}, false)
	return state, err
}

type Changes struct {
	OldState       string   `json:"oldState"`
	NewState       string   `json:"newState"`
	HasMoreChanges bool     `json:"hasMoreChanges"`
	Created        []string `json:"created"`
	Updated        []string `json:"updated"`
	Destroyed      []string `json:"destroyed"`
}

func (c *Client) EmailChanges(ctx context.Context, since string, maxChanges int) (*Changes, error) {
	args := map[string]any{"sinceState": since}
	if maxChanges > 0 {
		args["maxChanges"] = maxChanges
	}
	var out Changes
	if err := c.call(ctx, CapMail, mailUsing, "Email/changes", args, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

type Thread struct {
	ID       string   `json:"id"`
	EmailIDs []string `json:"emailIds"`
}

func (c *Client) GetThreads(ctx context.Context, ids []string) ([]Thread, error) {
	var out struct {
		List []Thread `json:"list"`
	}
	if err := c.call(ctx, CapMail, mailUsing, "Thread/get", map[string]any{"ids": ids}, &out); err != nil {
		return nil, err
	}
	return out.List, nil
}

type Mailbox struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId,omitempty"`
	Role     string `json:"role,omitempty"`
}

func (c *Client) Mailboxes(ctx context.Context) ([]Mailbox, error) {
	var out struct {
		List []Mailbox `json:"list"`
	}
	if err := c.call(ctx, CapMail, mailUsing, "Mailbox/get", map[string]any{"ids": nil}, &out); err != nil {
		return nil, err
	}
	return out.List, nil
}

type Identity struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	MayDelete bool   `json:"mayDelete"`
}

func (c *Client) Identities(ctx context.Context) ([]Identity, error) {
	var out struct {
		List []Identity `json:"list"`
	}
	err := c.call(ctx, CapSubmission, []string{CapCore, CapMail, CapSubmission}, "Identity/get", map[string]any{"ids": nil}, &out)
	if err != nil {
		return nil, err
	}
	return out.List, nil
}

// PatchObject is a JMAP patch: paths to new values, nil to remove.
type PatchObject map[string]any

// UpdateEmails applies patches (keywords, mailboxIds) and returns the ones the
// server refused.
func (c *Client) UpdateEmails(ctx context.Context, update map[string]PatchObject) (map[string]*SetError, error) {
	var out struct {
		NotUpdated map[string]*SetError `json:"notUpdated"`
	}
	if err := c.call(ctx, CapMail, mailUsing, "Email/set", map[string]any{"update": update}, &out); err != nil {
		return nil, err
	}
	return out.NotUpdated, nil
}

type DraftAttachment struct {
	BlobID string
	Type   string
	Name   string
}

// Draft is an email to create and submit in one request.
type Draft struct {
	IdentityID string
	From       EmailAddress
	To, CC     []EmailAddress
	Subject    string
	// MessageID is the Message-ID without angle brackets. The bridge sets its
	// own so it knows the id before the server answers.
	MessageID  string
	InReplyTo  []string
	References []string
	TextBody   string
	HTMLBody   string

	Attachments []DraftAttachment

	DraftsMailboxID string
	SentMailboxID   string
}

type SendResult struct {
	EmailID      string
	ThreadID     string
	SubmissionID string
}

func (d *Draft) bodyStructure() map[string]any {
	var body map[string]any
	text := map[string]any{"partId": "text", "type": "text/plain"}
	switch {
	case d.HTMLBody != "" && d.TextBody != "":
		body = map[string]any{"type": "multipart/alternative", "subParts": []any{
			text, map[string]any{"partId": "html", "type": "text/html"},
		}}
	case d.HTMLBody != "":
		body = map[string]any{"partId": "html", "type": "text/html"}
	default:
		body = text
	}
	if len(d.Attachments) == 0 {
		return body
	}
	parts := []any{body}
	for _, a := range d.Attachments {
		parts = append(parts, map[string]any{"blobId": a.BlobID, "type": a.Type, "name": a.Name, "disposition": "attachment"})
	}
	return map[string]any{"type": "multipart/mixed", "subParts": parts}
}

// SendEmail creates the draft and submits it in one request. On success the
// server moves it from Drafts to Sent, clears $draft and sets $seen.
func (c *Client) SendEmail(ctx context.Context, d *Draft) (*SendResult, error) {
	s, err := c.Session(ctx)
	if err != nil {
		return nil, err
	}
	if d.DraftsMailboxID == "" || d.SentMailboxID == "" {
		return nil, errors.New("jmap: drafts and sent mailboxes are required")
	}
	acct := s.AccountID(CapMail)
	email := map[string]any{
		"mailboxIds":    map[string]bool{d.DraftsMailboxID: true},
		"keywords":      map[string]bool{"$draft": true, "$seen": true},
		"from":          []EmailAddress{d.From},
		"to":            nonNil(d.To),
		"subject":       d.Subject,
		"bodyStructure": d.bodyStructure(),
		"bodyValues":    map[string]any{},
	}
	if len(d.CC) > 0 {
		email["cc"] = d.CC
	}
	if d.MessageID != "" {
		email["messageId"] = []string{d.MessageID}
	}
	if len(d.InReplyTo) > 0 {
		email["inReplyTo"] = d.InReplyTo
	}
	if len(d.References) > 0 {
		email["references"] = d.References
	}
	values := email["bodyValues"].(map[string]any)
	if d.TextBody != "" || d.HTMLBody == "" {
		values["text"] = map[string]any{"value": d.TextBody}
	}
	if d.HTMLBody != "" {
		values["html"] = map[string]any{"value": d.HTMLBody}
	}
	var rcpt []map[string]string
	for _, list := range [][]EmailAddress{d.To, d.CC} {
		for _, a := range list {
			rcpt = append(rcpt, map[string]string{"email": a.Email})
		}
	}
	resps, err := c.Call(ctx, []string{CapCore, CapMail, CapSubmission},
		Invocation{Name: "Email/set", CallID: "0", Args: map[string]any{
			"accountId": acct,
			"create":    map[string]any{"draft": email},
		}},
		Invocation{Name: "EmailSubmission/set", CallID: "1", Args: map[string]any{
			"accountId": s.AccountID(CapSubmission),
			"create": map[string]any{"send": map[string]any{
				"emailId":    "#draft",
				"identityId": d.IdentityID,
				"envelope": map[string]any{
					"mailFrom": map[string]string{"email": d.From.Email},
					"rcptTo":   rcpt,
				},
			}},
			"onSuccessUpdateEmail": map[string]any{"#send": PatchObject{
				"mailboxIds/" + d.DraftsMailboxID: nil,
				"mailboxIds/" + d.SentMailboxID:   true,
				"keywords/$draft":                 nil,
				"keywords/$seen":                  true,
			}},
		}},
	)
	if err != nil {
		return nil, err
	}
	var created struct {
		Created    map[string]Email     `json:"created"`
		NotCreated map[string]*SetError `json:"notCreated"`
	}
	if err = result(resps, "Email/set", "0", &created); err != nil {
		return nil, err
	}
	if se := created.NotCreated["draft"]; se != nil {
		return nil, se
	}
	draft, ok := created.Created["draft"]
	if !ok || draft.ID == "" {
		return nil, errors.New("jmap: Email/set created no draft")
	}
	var submitted struct {
		Created    map[string]struct{ ID string } `json:"created"`
		NotCreated map[string]*SetError           `json:"notCreated"`
	}
	if err = result(resps, "EmailSubmission/set", "1", &submitted); err != nil {
		return nil, err
	}
	if se := submitted.NotCreated["send"]; se != nil {
		return nil, se
	}
	return &SendResult{EmailID: draft.ID, ThreadID: draft.ThreadID, SubmissionID: submitted.Created["send"].ID}, nil
}

func nonNil(a []EmailAddress) []EmailAddress {
	if a == nil {
		return []EmailAddress{}
	}
	return a
}
