package connector

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/event"
)

func TestPersonChatInfo(t *testing.T) {
	c, fm := newTestClient(t)
	fm.addCard(aliceCard())
	_ = c.loadCards(context.Background())
	p := c.dir.personFor("alice@example.com", "")
	info := c.personChatInfo(p, "C1")
	if *info.Type != database.RoomTypeDM || info.Members.OtherUserID != "mailto:alice@example.com" || !info.CanBackfill {
		t.Errorf("info %+v", info)
	}
	if len(info.Members.MemberMap) != 2 || !info.Members.MemberMap[c.GetUserID()].IsFromMe {
		t.Errorf("members %+v", info.Members.MemberMap)
	}
	if info.UserLocal != nil {
		t.Error("default_notifications all must leave push rules alone")
	}
	portal := &bridgev2.Portal{Portal: &database.Portal{Metadata: &PortalMetadata{}}}
	if !info.ExtraUpdates(context.Background(), portal) {
		t.Error("metadata not filled")
	}
	if m := portal.Metadata.(*PortalMetadata); m.Kind != portalKindPerson || m.CardID != "C1" {
		t.Errorf("meta %+v", m)
	}
}

// Ruling 16: quiet makes new rooms mentions-only. bridgev2 applies the mute
// through double puppeting as a room push rule with no actions, only when the
// room is created (mute_only_on_create).
func TestQuietNotifications(t *testing.T) {
	c, _ := newTestClient(t)
	c.Main.Config.DefaultNotifications = NotificationsQuiet
	info := c.personChatInfo(c.dir.personFor("bob@example.net", ""), "")
	if info.UserLocal == nil || info.UserLocal.MutedUntil == nil || !info.UserLocal.MutedUntil.Equal(event.MutedForever) {
		t.Errorf("user local %+v", info.UserLocal)
	}
	_ = time.Now
}

func TestCapabilitiesAdvertiseStartChat(t *testing.T) {
	caps := (&EmailConnector{}).GetCapabilities()
	r := caps.Provisioning.ResolveIdentifier
	if !r.CreateDM || !r.LookupEmail || !r.LookupPhone || !r.ContactList || !r.Search {
		t.Errorf("resolve caps %+v", r)
	}
}

func TestSpaceNamedAfterNetwork(t *testing.T) {
	req := &mautrix.ReqCreateRoom{Name: "Fastmail (me@example.org)"}
	(&EmailClient{Main: &EmailConnector{}}).CustomizePersonalFilteringSpace(req)
	if req.Name != "Fastmail" {
		t.Errorf("got %q", req.Name)
	}
}
