package connector

// Which room an email goes to (rulings 2 and 9).
//
//   - Mail with one other person goes to that person's room, if they were
//     started from a client; anyone else's mail stays in Fastmail.
//   - Mail where the user is only BCC'd goes to the sender's room, and
//     replies there go to the sender only.
//   - Mail with several other people (To and CC) goes to the group room for
//     that set of people, created on first use, when at least one of them
//     was started. A thread stays in its group room when someone is newly
//     CC'd; they join with a notice. Only live mail adds people: history
//     with someone the thread's room does not have goes by its own people
//     (routeHistory). bridge_group_threads off sends such mail to the
//     sender's room instead.
//   - Mail the user sent only to their own addresses goes to the
//     note-to-self room of the address it was sent to, if that room was
//     started from a client.
//   - Mailing list posts (List-Id) stay in Fastmail unless bridge_list_mail.
//   - Drafts, Trash and Spam are never bridged.

import (
	"context"
	"slices"

	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

type route struct {
	portalID networkid.PortalID
	kind     string
	// Group rooms: everyone in the room after this email, and the people it
	// adds.
	people []string
	joined []string
	// newPortal: a group room that does not exist yet.
	newPortal bool
	// moved: a group room whose stored people name someone by a key that
	// is no longer theirs (currentPeople), so its people are recorded again.
	moved bool
	// replyOnlySender: BCC'd mail, or group mail sent to the sender's room.
	replyOnlySender bool
	fromMe          bool
	// self: a note to self, from the user to only their own addresses.
	self bool
}

// groupChanged reports a group room whose people this email changes or
// re-records, so they are stored and the room is resynced.
func (r *route) groupChanged() bool {
	return r.kind == portalKindGroup && (r.newPortal || r.moved || len(r.joined) > 0)
}

func firstAddress(list []jmap.EmailAddress) string {
	for _, a := range list {
		if n := normalizeAddress(a.Email); n != "" {
			return n
		}
	}
	return ""
}

// skipMailbox reports mail that lives only in Drafts, Trash or Spam.
func (c *EmailClient) skipMailbox(e *jmap.Email) bool {
	if e.Keywords["$draft"] {
		return true
	}
	skip := map[string]bool{}
	for _, role := range []string{"drafts", "trash", "junk"} {
		if id := c.mailbox(role); id != "" {
			skip[id] = true
		}
	}
	for mb, in := range e.MailboxIDs {
		if in && !skip[mb] {
			return false
		}
	}
	return len(e.MailboxIDs) > 0
}

// personPortal is the started room of whoever address belongs to, or "".
func (c *EmailClient) personPortal(ctx context.Context, address string) (networkid.PortalID, error) {
	if id, err := c.store.portalForAddress(ctx, address); id != "" || err != nil {
		return id, err
	}
	// Another address on the same card may be the one in the room.
	return c.existingPersonPortal(ctx, c.dir.personFor(address, ""))
}

// routeEmail decides a live email's room, or nil when it is not bridged.
func (c *EmailClient) routeEmail(ctx context.Context, e *jmap.Email) (*route, error) {
	return c.route(ctx, e, true)
}

// routeHistory is routeEmail for backfill, which adds nobody to a thread's
// group room. Backfill reads newest first, so a person on an older email
// who is not in the room was left out of the thread later, not newly CC'd.
// Such an email goes to the room of the people it was between.
func (c *EmailClient) routeHistory(ctx context.Context, e *jmap.Email) (*route, error) {
	return c.route(ctx, e, false)
}

// route decides an email's room, or nil when it is not bridged. mayJoin
// lets it add people to the group room its thread is in.
func (c *EmailClient) route(ctx context.Context, e *jmap.Email, mayJoin bool) (*route, error) {
	if c.skipMailbox(e) {
		return nil, nil
	}
	if e.ListID != "" && !c.Main.Config.BridgeListMail {
		return nil, nil
	}
	// Someone else's mail with From rewritten to one of the user's
	// addresses (aliasmail.go).
	if isAliasForward(e) {
		return nil, nil
	}
	from := firstAddress(e.From)
	if from == "" {
		return nil, nil
	}
	fromMe := c.isMine(from)

	var others []*person
	seen := map[string]bool{}
	addressedMe := false
	for _, list := range [][]jmap.EmailAddress{e.From, e.To, e.CC} {
		for _, a := range list {
			n := normalizeAddress(a.Email)
			if n == "" {
				continue
			}
			if c.isMine(n) {
				addressedMe = addressedMe || n != from
				continue
			}
			p := c.dir.personFor(n, a.Name)
			if !seen[p.Key] {
				seen[p.Key] = true
				others = append(others, p)
			}
		}
	}
	if len(others) == 0 {
		if fromMe {
			return c.selfRoute(ctx, e)
		}
		return nil, nil
	}
	senderOnly := func() (*route, error) {
		portal, err := c.personPortal(ctx, from)
		if portal == "" || err != nil {
			return nil, err
		}
		return &route{portalID: portal, kind: portalKindPerson, replyOnlySender: true}, nil
	}
	if !fromMe && !addressedMe {
		// Only BCC'd.
		return senderOnly()
	}

	// A thread already in a group room stays there, except history with
	// someone who is not in it.
	if e.ThreadID != "" {
		if tp, err := c.store.portalForThread(ctx, e.ThreadID); err != nil {
			return nil, err
		} else if isGroupPortal(tp) {
			stored, err := c.store.groupPeople(ctx, tp)
			if err != nil {
				return nil, err
			}
			current := c.currentPeople(stored)
			r := &route{portalID: tp, kind: portalKindGroup, people: current, fromMe: fromMe,
				moved: len(stored) > 0 && !slices.Equal(slices.Sorted(slices.Values(stored)), current)}
			for _, p := range others {
				if !slices.Contains(r.people, p.Key) {
					r.people = append(r.people, p.Key)
					r.joined = append(r.joined, p.Key)
				}
			}
			if mayJoin || len(r.joined) == 0 {
				slices.Sort(r.people)
				return r, nil
			}
		}
	}

	if len(others) == 1 {
		portal, err := c.personPortal(ctx, others[0].primary())
		if portal == "" || err != nil {
			return nil, err
		}
		return &route{portalID: portal, kind: portalKindPerson, fromMe: fromMe}, nil
	}
	if !c.Main.Config.BridgeGroupThreads {
		if fromMe {
			return nil, nil
		}
		return senderOnly()
	}
	anyStarted := false
	keys := make([]string, 0, len(others))
	for _, p := range others {
		keys = append(keys, p.Key)
		if !anyStarted {
			if portal, err := c.personPortal(ctx, p.primary()); err != nil {
				return nil, err
			} else if portal != "" {
				anyStarted = true
			}
		}
	}
	if !anyStarted {
		return nil, nil
	}
	slices.Sort(keys)
	r := &route{kind: portalKindGroup, people: keys, fromMe: fromMe}
	existing, err := c.store.portalForGroup(ctx, groupKey(keys))
	if err != nil {
		return nil, err
	}
	if existing != "" {
		r.portalID = existing
	} else {
		r.portalID = groupPortalID(keys)
		r.newPortal = true
	}
	return r, nil
}

// selfRoute places mail the user sent only to their own addresses: the
// note-to-self room of the first recipient (To, then CC) that has one. The
// room is started like any person's (create_dm), so a self-send to an
// address without one stays in Fastmail.
func (c *EmailClient) selfRoute(ctx context.Context, e *jmap.Email) (*route, error) {
	for _, list := range [][]jmap.EmailAddress{e.To, e.CC} {
		for _, a := range list {
			n := normalizeAddress(a.Email)
			if n == "" {
				continue
			}
			portal, err := c.existingPersonPortal(ctx, c.selfPerson(n))
			if err != nil {
				return nil, err
			}
			if portal != "" {
				return &route{portalID: portal, kind: portalKindPerson, fromMe: true, self: true}, nil
			}
		}
	}
	return nil, nil
}

// recordRoute remembers the thread's room and a group room's people.
func (c *EmailClient) recordRoute(ctx context.Context, e *jmap.Email, r *route) error {
	if err := c.store.putThread(ctx, e.ThreadID, r.portalID); err != nil {
		return err
	}
	if r.groupChanged() {
		return c.store.putGroup(ctx, r.portalID, r.people)
	}
	return nil
}
