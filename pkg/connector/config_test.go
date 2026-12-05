package connector

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The design's toggle table, key by key with its default.
func TestExampleConfigDefaults(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte(ExampleConfig), &c); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name string
		ok   bool
	}{
		{"sync_scope vips", c.SyncScope == SyncScopeVIPs},
		{"vip_group_name VIPs", c.VIPGroup == "VIPs"},
		{"backfill.initial_batch 50", c.Backfill.InitialBatch == 50},
		{"backfill.max_age unset", c.Backfill.MaxAge == "" && c.MaxAge() == 0},
		{"send_delay_seconds 60", c.SendDelaySeconds == 60},
		{"pending_reaction on", c.PendingReaction},
		{"strip_quotes on", c.StripQuotes},
		{"strip_signatures on", c.StripSignatures},
		{"attach_original on", c.AttachOriginal},
		{"bridge_group_threads on", c.BridgeGroupThreads},
		{"max_new_group_rooms 25", c.MaxNewGroupRooms == 25},
		{"min_inline_image_kb 10", c.MinInlineImageKB == 10},
		{"max_attachment_mb homeserver limit", c.MaxAttachmentMB == 0},
		{"sync_read_state on", c.SyncReadState},
		{"sync_flags_as_pins on", c.SyncFlagsAsPins},
		{"sync_deletes on", c.SyncDeletes},
		{"remote_avatar_lookup off", !c.RemoteAvatarLookup},
		{"default_notifications all", c.DefaultNotifications == NotificationsAll},
		{"send_corrections off", !c.SendCorrections},
		{"bridge_list_mail off", !c.BridgeListMail},
	}
	for _, ch := range checks {
		if !ch.ok {
			t.Errorf("default wrong: %s", ch.name)
		}
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 0, "48h": 48 * time.Hour, "2d": 48 * time.Hour, "1w": 7 * 24 * time.Hour, "2y": 730 * 24 * time.Hour,
	} {
		got, err := parseAge(in)
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"x", "-1d", "3q"} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestConfigRejectsBadNotifications(t *testing.T) {
	c := Config{DefaultNotifications: "loud"}
	if err := c.PostProcess(); err == nil {
		t.Error("accepted default_notifications: loud")
	}
}
