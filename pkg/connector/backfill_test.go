package connector

import (
	"context"
	"fmt"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

func testPortal(id networkid.PortalID, meta *PortalMetadata) *bridgev2.Portal {
	return &bridgev2.Portal{Portal: &database.Portal{
		PortalKey: networkid.PortalKey{ID: id, Receiver: "u1"},
		MXID:      "!room:example.org",
		Metadata:  meta,
	}}
}

// history adds n emails with Bob, one an hour, oldest first, plus noise.
func history(fm *fakeMail, n int) {
	for i := 0; i < n; i++ {
		from, to := "bob@example.net", "me@example.org"
		if i%3 == 2 {
			from, to = "me@example.org", "bob@example.net"
		}
		e := mkEmail(fmt.Sprintf("M%03d", i), fmt.Sprintf("T%03d", i/2), from, []string{to}, nil)
		e.ReceivedAt = t0.Add(time.Duration(i) * time.Hour)
		fm.addEmail(e)
	}
	trash := mkEmail("TRASHED", "TX", "bob@example.net", []string{"me@example.org"}, nil)
	trash.MailboxIDs = map[string]bool{"trash": true}
	spam := mkEmail("SPAM", "TY", "bob@example.net", []string{"me@example.org"}, nil)
	spam.MailboxIDs = map[string]bool{"spam": true}
	other := mkEmail("OTHER", "TZ", "carol@example.net", []string{"me@example.org"}, nil)
	group := mkEmail("GROUP", "TG", "bob@example.net", []string{"me@example.org", "dave@example.net"}, nil)
	fm.addEmail(trash)
	fm.addEmail(spam)
	fm.addEmail(other)
	fm.addEmail(group)
}

func ids(resp *bridgev2.FetchMessagesResponse) []string {
	var out []string
	for _, m := range resp.Messages {
		out = append(out, string(m.ID))
	}
	return out
}

// Ruling 3: newest 50 first, then the rest in batches through the queue,
// Trash and Spam skipped, sent mail as the user's own.
func TestBackfillNewestFirstThenOlder(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	c.uploader = &fakeUploader{}
	c.Main.Config.Backfill.InitialBatch = 5
	c.Main.Config.AttachOriginal = false
	history(fm, 12)
	portalID := startChat(t, c, "bob@example.net")
	portal := testPortal(portalID, &PortalMetadata{Kind: portalKindPerson})

	first, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, Forward: true, Count: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(first)
	if fmt.Sprint(got) != "[M007 M008 M009 M010 M011]" {
		t.Errorf("initial batch %v", got)
	}
	for _, m := range first.Messages {
		if m.ID == "M008" && !m.Sender.IsFromMe {
			t.Error("sent mail must be the user's own message")
		}
		if m.ID == "M007" && m.Sender.Sender != "mailto:bob@example.net" {
			t.Errorf("sender %+v", m.Sender)
		}
	}

	anchor := &database.Message{ID: "M007", Timestamp: t0.Add(7 * time.Hour)}
	back, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, AnchorMessage: anchor, Count: 4})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids(back)) != "[M003 M004 M005 M006]" || !back.HasMore {
		t.Errorf("backward batch %v more %v", ids(back), back.HasMore)
	}
	rest, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: portal, AnchorMessage: anchor, Count: 4, Cursor: back.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids(rest)) != "[M000 M001 M002]" || rest.HasMore {
		t.Errorf("last batch %v more %v", ids(rest), rest.HasMore)
	}
}

func TestBackfillMaxAge(t *testing.T) {
	ctx := context.Background()
	c, fm := newTestClient(t)
	c.uploader = &fakeUploader{}
	c.Main.Config.AttachOriginal = false
	history(fm, 10)
	c.Main.Config.Backfill.maxAge = 3 * time.Hour
	nowFunc = func() time.Time { return t0.Add(10 * time.Hour) }
	defer func() { nowFunc = time.Now }()
	portalID := startChat(t, c, "bob@example.net")
	resp, err := c.FetchMessages(ctx, bridgev2.FetchMessagesParams{Portal: testPortal(portalID, &PortalMetadata{Kind: portalKindPerson}), Forward: true, Count: 50})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids(resp)) != "[M007 M008 M009]" {
		t.Errorf("max_age: %v", ids(resp))
	}
}
