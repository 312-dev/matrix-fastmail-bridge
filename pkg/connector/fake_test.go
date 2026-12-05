package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// fakeMail is an in-memory Fastmail. It filters and sorts emails well enough
// for the queries the connector makes, and records every write.
type fakeMail struct {
	mu sync.Mutex

	session    *jmap.Session
	emails     map[string]*jmap.Email
	mailboxes  []jmap.Mailbox
	identities []jmap.Identity
	cards      map[string]*jmap.Card
	blobs      map[string][]byte
	threads    map[string][]string

	emailState string
	cardState  string
	changes    map[string]*jmap.Changes
	cardChgs   map[string]*jmap.Changes

	sent        []*jmap.Draft
	sendErr     error
	updates     []map[string]jmap.PatchObject
	cardUpdates map[string][]jmap.PatchObject
	cardCreates [][]string
	uploads     [][]byte
	queries     []jmap.EmailQuery
	nextID      int
}

func newFakeMail() *fakeMail {
	return &fakeMail{
		session: &jmap.Session{
			Capabilities: map[string]json.RawMessage{
				jmap.CapCore: nil, jmap.CapMail: nil, jmap.CapSubmission: nil, jmap.CapContacts: nil,
			},
			PrimaryAccounts: map[string]string{jmap.CapMail: "u1", jmap.CapContacts: "u1", jmap.CapSubmission: "u1"},
			Username:        "me@example.org",
			APIURL:          "https://api.example.org/jmap/api/",
		},
		emails: map[string]*jmap.Email{},
		mailboxes: []jmap.Mailbox{
			{ID: "inbox", Name: "Inbox", Role: "inbox"},
			{ID: "sent", Name: "Sent", Role: "sent"},
			{ID: "drafts", Name: "Drafts", Role: "drafts"},
			{ID: "trash", Name: "Trash", Role: "trash"},
			{ID: "spam", Name: "Spam", Role: "junk"},
			{ID: "archive", Name: "Archive", Role: "archive"},
		},
		identities: []jmap.Identity{
			{ID: "I1", Name: "Me", Email: "me@example.org"},
			{ID: "I2", Name: "Me", Email: "alias@example.org", MayDelete: true},
		},
		cards:       map[string]*jmap.Card{},
		blobs:       map[string][]byte{},
		threads:     map[string][]string{},
		changes:     map[string]*jmap.Changes{},
		cardChgs:    map[string]*jmap.Changes{},
		cardUpdates: map[string][]jmap.PatchObject{},
		emailState:  "e0",
		cardState:   "c0",
	}
}

func (f *fakeMail) addEmail(e *jmap.Email) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emails[e.ID] = e
	if e.ThreadID != "" {
		f.threads[e.ThreadID] = append(f.threads[e.ThreadID], e.ID)
	}
}

func (f *fakeMail) addCard(c *jmap.Card) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards[c.ID] = c
}

func (f *fakeMail) Session(ctx context.Context) (*jmap.Session, error) { return f.session, nil }

func addrMatch(list []jmap.EmailAddress, q string) bool {
	for _, a := range list {
		if strings.Contains(strings.ToLower(a.Email), strings.ToLower(q)) {
			return true
		}
	}
	return false
}

func matchFilter(e *jmap.Email, filter any) bool {
	switch fl := filter.(type) {
	case nil:
		return true
	case jmap.FilterOperator:
		switch fl.Operator {
		case "AND":
			for _, c := range fl.Conditions {
				if !matchFilter(e, c) {
					return false
				}
			}
			return true
		case "OR":
			for _, c := range fl.Conditions {
				if matchFilter(e, c) {
					return true
				}
			}
			return false
		case "NOT":
			for _, c := range fl.Conditions {
				if matchFilter(e, c) {
					return false
				}
			}
			return true
		}
	case jmap.EmailFilter:
		if fl.From != "" && !addrMatch(e.From, fl.From) {
			return false
		}
		if fl.To != "" && !addrMatch(e.To, fl.To) {
			return false
		}
		if fl.CC != "" && !addrMatch(e.CC, fl.CC) {
			return false
		}
		if fl.BCC != "" && !addrMatch(e.BCC, fl.BCC) {
			return false
		}
		for _, mb := range fl.InMailboxOtherThan {
			if e.MailboxIDs[mb] && len(e.MailboxIDs) == 1 {
				return false
			}
		}
		if fl.InMailbox != "" && !e.MailboxIDs[fl.InMailbox] {
			return false
		}
		if fl.After != nil && e.ReceivedAt.Before(*fl.After) {
			return false
		}
		if fl.Before != nil && !e.ReceivedAt.Before(*fl.Before) {
			return false
		}
		if len(fl.Header) == 2 {
			if !strings.EqualFold(fl.Header[0], "Message-ID") {
				panic("fake: only Message-ID header filters")
			}
			if len(e.MessageID) == 0 || !strings.Contains("<"+e.MessageID[0]+">", fl.Header[1]) {
				return false
			}
		}
		if fl.NotKeyword != "" && e.Keywords[fl.NotKeyword] {
			return false
		}
		if fl.HasKeyword != "" && !e.Keywords[fl.HasKeyword] {
			return false
		}
		return true
	}
	panic(fmt.Sprintf("fake: unsupported filter %T", filter))
}

func (f *fakeMail) QueryEmails(ctx context.Context, q jmap.EmailQuery) (*jmap.QueryResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	var list []*jmap.Email
	for _, e := range f.emails {
		if matchFilter(e, q.Filter) {
			list = append(list, e)
		}
	}
	asc := len(q.Sort) > 0 && q.Sort[0].IsAscending
	sort.Slice(list, func(i, j int) bool {
		if list[i].ReceivedAt.Equal(list[j].ReceivedAt) {
			return list[i].ID < list[j].ID != !asc
		}
		return list[i].ReceivedAt.Before(list[j].ReceivedAt) == asc
	})
	start := q.Position
	if q.Anchor != "" {
		start = -1
		for i, e := range list {
			if e.ID == q.Anchor {
				start = i + q.AnchorOffset
			}
		}
		if start < 0 {
			return nil, &jmap.MethodError{Method: "Email/query", Type: "anchorNotFound"}
		}
	}
	res := &jmap.QueryResult{Total: len(list), Position: start}
	for i := start; i < len(list) && (q.Limit == 0 || len(res.IDs) < q.Limit); i++ {
		if i >= 0 {
			res.IDs = append(res.IDs, list[i].ID)
		}
	}
	return res, nil
}

func (f *fakeMail) GetEmails(ctx context.Context, ids []string, properties []string, bodyValues bool) ([]jmap.Email, []string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []jmap.Email
	var notFound []string
	for _, id := range ids {
		if e, ok := f.emails[id]; ok {
			out = append(out, *e)
		} else {
			notFound = append(notFound, id)
		}
	}
	return out, notFound, f.emailState, nil
}

func (f *fakeMail) EmailState(ctx context.Context) (string, error) { return f.emailState, nil }

func (f *fakeMail) EmailChanges(ctx context.Context, since string, maxChanges int) (*jmap.Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.changes[since]
	if !ok {
		if since == f.emailState {
			return &jmap.Changes{OldState: since, NewState: since}, nil
		}
		return nil, &jmap.MethodError{Method: "Email/changes", Type: "cannotCalculateChanges"}
	}
	return ch, nil
}

func (f *fakeMail) GetThreads(ctx context.Context, ids []string) ([]jmap.Thread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []jmap.Thread
	for _, id := range ids {
		emailIDs := append([]string(nil), f.threads[id]...)
		sort.Slice(emailIDs, func(i, j int) bool {
			return f.emails[emailIDs[i]].ReceivedAt.Before(f.emails[emailIDs[j]].ReceivedAt)
		})
		out = append(out, jmap.Thread{ID: id, EmailIDs: emailIDs})
	}
	return out, nil
}

func (f *fakeMail) Mailboxes(ctx context.Context) ([]jmap.Mailbox, error) { return f.mailboxes, nil }

func (f *fakeMail) Identities(ctx context.Context) ([]jmap.Identity, error) {
	return f.identities, nil
}

func (f *fakeMail) UpdateEmails(ctx context.Context, update map[string]jmap.PatchObject) (map[string]*jmap.SetError, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, update)
	notUpdated := map[string]*jmap.SetError{}
	for id, patch := range update {
		e, ok := f.emails[id]
		if !ok {
			notUpdated[id] = &jmap.SetError{Type: "notFound"}
			continue
		}
		for path, v := range patch {
			kind, key, _ := strings.Cut(path, "/")
			switch kind {
			case "keywords":
				if e.Keywords == nil {
					e.Keywords = map[string]bool{}
				}
				if v == nil {
					delete(e.Keywords, key)
				} else {
					e.Keywords[key] = true
				}
			case "mailboxIds":
				if key == "" {
					e.MailboxIDs = map[string]bool{}
					for k := range v.(map[string]bool) {
						e.MailboxIDs[k] = true
					}
				} else if v == nil {
					delete(e.MailboxIDs, key)
				} else {
					e.MailboxIDs[key] = true
				}
			}
		}
	}
	return notUpdated, nil
}

func (f *fakeMail) SendEmail(ctx context.Context, d *jmap.Draft) (*jmap.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.sent = append(f.sent, d)
	f.nextID++
	id := fmt.Sprintf("S%d", f.nextID)
	return &jmap.SendResult{EmailID: id, ThreadID: "T-" + id, SubmissionID: "sub-" + id}, nil
}

func (f *fakeMail) Upload(ctx context.Context, data []byte, contentType string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, data)
	id := fmt.Sprintf("blob%d", len(f.uploads))
	f.blobs[id] = data
	return id, nil
}

func (f *fakeMail) Download(ctx context.Context, blobID, contentType, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.blobs[blobID]
	if !ok {
		return nil, errors.New("fake: no such blob " + blobID)
	}
	return b, nil
}

func (f *fakeMail) GetCards(ctx context.Context, ids []string) ([]jmap.Card, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []jmap.Card
	if ids == nil {
		for _, c := range f.cards {
			out = append(out, *c)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	} else {
		for _, id := range ids {
			if c, ok := f.cards[id]; ok {
				out = append(out, *c)
			}
		}
	}
	return out, f.cardState, nil
}

func (f *fakeMail) CardChanges(ctx context.Context, since string) (*jmap.Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch, ok := f.cardChgs[since]; ok {
		return ch, nil
	}
	if since == f.cardState {
		return &jmap.Changes{OldState: since, NewState: since}, nil
	}
	return nil, &jmap.MethodError{Method: "ContactCard/changes", Type: "cannotCalculateChanges"}
}

func (f *fakeMail) DefaultAddressBook(ctx context.Context) (string, error) { return "ab", nil }

func (f *fakeMail) CreateCard(ctx context.Context, addressBookID, name string, addresses []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cardCreates = append(f.cardCreates, append([]string{name}, addresses...))
	id := fmt.Sprintf("C-new%d", len(f.cardCreates))
	card := &jmap.Card{ID: id, AddressBookIDs: map[string]bool{addressBookID: true}, Name: &jmap.CardName{Full: name}, Emails: map[string]jmap.CardEmail{}}
	for i, a := range addresses {
		card.Emails[fmt.Sprintf("e%d", i)] = jmap.CardEmail{Address: a, Pref: i + 1}
	}
	f.cards[id] = card
	return id, nil
}

func (f *fakeMail) UpdateCard(ctx context.Context, id string, patch jmap.PatchObject) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	card, ok := f.cards[id]
	if !ok {
		return &jmap.SetError{Type: "notFound"}
	}
	f.cardUpdates[id] = append(f.cardUpdates[id], patch)
	for path, v := range patch {
		kind, key, _ := strings.Cut(path, "/")
		if kind != "emails" {
			continue
		}
		if card.Emails == nil {
			card.Emails = map[string]jmap.CardEmail{}
		}
		if v == nil {
			delete(card.Emails, key)
		} else {
			card.Emails[key] = jmap.CardEmail{Address: v.(map[string]any)["address"].(string)}
		}
	}
	return nil
}

func (f *fakeMail) RunEventSource(ctx context.Context, types []string, pingSeconds int, onChange func(jmap.StateChange), onConnect func()) error {
	if onConnect != nil {
		onConnect()
	}
	<-ctx.Done()
	return ctx.Err()
}

var _ MailAPI = (*fakeMail)(nil)
