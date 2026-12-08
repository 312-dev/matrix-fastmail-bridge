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
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	up "go.mau.fi/util/configupgrade"
	"gopkg.in/yaml.v3"
)

//go:embed example-config.yaml
var ExampleConfig string

const (
	SyncScopeVIPs = "vips"
	SyncScopeAll  = "all"

	NotificationsAll   = "all"
	NotificationsQuiet = "quiet"
)

type BackfillConfig struct {
	InitialBatch int    `yaml:"initial_batch"`
	MaxAge       string `yaml:"max_age"`

	maxAge time.Duration `yaml:"-"`
}

type Config struct {
	SessionURL string         `yaml:"session_url"`
	SyncScope  string         `yaml:"sync_scope"`
	VIPGroup   string         `yaml:"vip_group_name"`
	Backfill   BackfillConfig `yaml:"backfill"`

	SendDelaySeconds int  `yaml:"send_delay_seconds"`
	PendingReaction  bool `yaml:"pending_reaction"`

	StripQuotes     bool `yaml:"strip_quotes"`
	StripSignatures bool `yaml:"strip_signatures"`
	AttachOriginal  bool `yaml:"attach_original"`

	BridgeGroupThreads bool `yaml:"bridge_group_threads"`
	MaxNewGroupRooms   int  `yaml:"max_new_group_rooms"`

	MinInlineImageKB int `yaml:"min_inline_image_kb"`
	MaxAttachmentMB  int `yaml:"max_attachment_mb"`

	SyncReadState   bool `yaml:"sync_read_state"`
	SyncFlagsAsPins bool `yaml:"sync_flags_as_pins"`
	SyncDeletes     bool `yaml:"sync_deletes"`

	RemoteAvatarLookup bool `yaml:"remote_avatar_lookup"`

	DefaultNotifications string `yaml:"default_notifications"`

	SendCorrections bool `yaml:"send_corrections"`
	QuoteReplies    bool `yaml:"quote_replies"`
	BridgeListMail  bool `yaml:"bridge_list_mail"`
}

type umConfig Config

func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	if err := node.Decode((*umConfig)(c)); err != nil {
		return err
	}
	return c.PostProcess()
}

func (c *Config) PostProcess() error {
	var err error
	c.Backfill.maxAge, err = parseAge(c.Backfill.MaxAge)
	if err != nil {
		return fmt.Errorf("backfill.max_age: %w", err)
	}
	if c.MaxNewGroupRooms < 0 {
		return fmt.Errorf("max_new_group_rooms must be 0 or more, not %d", c.MaxNewGroupRooms)
	}
	switch c.SyncScope {
	case "":
		c.SyncScope = SyncScopeVIPs
	case SyncScopeVIPs, SyncScopeAll:
	default:
		return fmt.Errorf("sync_scope must be %q or %q, not %q", SyncScopeVIPs, SyncScopeAll, c.SyncScope)
	}
	if c.VIPGroup == "" {
		c.VIPGroup = "VIPs"
	}
	switch c.DefaultNotifications {
	case "":
		c.DefaultNotifications = NotificationsAll
	case NotificationsAll, NotificationsQuiet:
	default:
		return fmt.Errorf("default_notifications must be %q or %q, not %q", NotificationsAll, NotificationsQuiet, c.DefaultNotifications)
	}
	if c.SendDelaySeconds < 0 {
		return fmt.Errorf("send_delay_seconds must not be negative")
	}
	return nil
}

// parseAge reads a Go duration or a whole number of days, weeks or years
// ("365d", "52w", "2y"). Empty is zero, meaning no limit.
func parseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	unit := map[byte]time.Duration{'d': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'y': 365 * 24 * time.Hour}[s[len(s)-1]]
	if unit != 0 {
		n, err := strconv.Atoi(s[:len(s)-1])
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid age %q", s)
		}
		return time.Duration(n) * unit, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid age %q", s)
	}
	return d, nil
}

// MaxAge is backfill.max_age parsed; zero means everything.
func (c *Config) MaxAge() time.Duration { return c.Backfill.maxAge }

func (c *Config) SendDelay() time.Duration {
	return time.Duration(c.SendDelaySeconds) * time.Second
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "session_url")
	helper.Copy(up.Str, "sync_scope")
	helper.Copy(up.Str, "vip_group_name")
	helper.Copy(up.Int, "backfill", "initial_batch")
	helper.Copy(up.Str, "backfill", "max_age")
	helper.Copy(up.Int, "send_delay_seconds")
	helper.Copy(up.Bool, "pending_reaction")
	helper.Copy(up.Bool, "strip_quotes")
	helper.Copy(up.Bool, "strip_signatures")
	helper.Copy(up.Bool, "attach_original")
	helper.Copy(up.Bool, "bridge_group_threads")
	helper.Copy(up.Int, "max_new_group_rooms")
	helper.Copy(up.Int, "min_inline_image_kb")
	helper.Copy(up.Int, "max_attachment_mb")
	helper.Copy(up.Bool, "sync_read_state")
	helper.Copy(up.Bool, "sync_flags_as_pins")
	helper.Copy(up.Bool, "sync_deletes")
	helper.Copy(up.Bool, "remote_avatar_lookup")
	helper.Copy(up.Str, "default_notifications")
	helper.Copy(up.Bool, "send_corrections")
	helper.Copy(up.Bool, "quote_replies")
	helper.Copy(up.Bool, "bridge_list_mail")
}

func (ec *EmailConnector) GetConfig() (string, any, up.Upgrader) {
	return ExampleConfig, &ec.Config, &up.StructUpgrader{
		SimpleUpgrader: up.SimpleUpgrader(upgradeConfig),
		Base:           ExampleConfig,
	}
}
