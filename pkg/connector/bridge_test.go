package connector

// An in-process bridgev2 Bridge around the connector: a real database,
// real portals and event loops, and a fake homeserver that records what
// the bridge sends. Tests that need bridgev2's own room creation and
// backfill (provisioning's create_dm, the portal event queue) use it.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/bridgeconfig"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// sentEvent is one event the bridge sent to the fake homeserver, in the
// order it was sent.
type sentEvent struct {
	Room      id.RoomID
	Sender    id.UserID
	Type      event.Type
	StateKey  string
	Content   *event.Content
	Timestamp time.Time
	EventID   id.EventID
}

// fakeHomeserver is a MatrixConnector and every MatrixAPI it hands out.
type fakeHomeserver struct {
	br *bridgev2.Bridge
	// onCreateRoom, if set, runs inside room creation, before the room
	// exists.
	onCreateRoom func()

	mu      sync.Mutex
	events  []sentEvent
	rooms   []id.RoomID
	nextEvt int
}

func (hs *fakeHomeserver) sent() []sentEvent {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return append([]sentEvent(nil), hs.events...)
}

// messages is the m.room.message events sent to a room.
func (hs *fakeHomeserver) messages(room id.RoomID) []sentEvent {
	var out []sentEvent
	for _, e := range hs.sent() {
		if e.Room == room && e.Type == event.EventMessage {
			out = append(out, e)
		}
	}
	return out
}

func (hs *fakeHomeserver) record(room id.RoomID, sender id.UserID, t event.Type, content *event.Content, ts time.Time) id.EventID {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.nextEvt++
	evtID := id.EventID(fmt.Sprintf("$hs%d", hs.nextEvt))
	if ts.IsZero() {
		ts = time.Now()
	}
	hs.events = append(hs.events, sentEvent{Room: room, Sender: sender, Type: t, Content: content, Timestamp: ts, EventID: evtID})
	return evtID
}

func (hs *fakeHomeserver) Init(br *bridgev2.Bridge)        { hs.br = br }
func (hs *fakeHomeserver) Start(ctx context.Context) error { return nil }
func (hs *fakeHomeserver) PreStop()                        {}
func (hs *fakeHomeserver) Stop()                           {}
func (hs *fakeHomeserver) GetCapabilities() *bridgev2.MatrixCapabilities {
	return &bridgev2.MatrixCapabilities{}
}

func (hs *fakeHomeserver) ParseGhostMXID(userID id.UserID) (networkid.UserID, bool) {
	local, _, _ := userID.Parse()
	if !strings.HasPrefix(local, "fastmail_") {
		return "", false
	}
	return networkid.UserID(strings.TrimPrefix(local, "fastmail_")), true
}

func (hs *fakeHomeserver) FormatGhostMXID(userID networkid.UserID) id.UserID {
	return id.NewUserID("fastmail_"+string(userID), "example.org")
}

func (hs *fakeHomeserver) GhostIntent(userID networkid.UserID) bridgev2.MatrixAPI {
	return &fakeIntent{hs: hs, mxid: hs.FormatGhostMXID(userID)}
}

func (hs *fakeHomeserver) NewUserIntent(ctx context.Context, userID id.UserID, accessToken string) (bridgev2.MatrixAPI, string, error) {
	return &fakeIntent{hs: hs, mxid: userID, doublePuppet: true}, accessToken, nil
}

func (hs *fakeHomeserver) BotIntent() bridgev2.MatrixAPI {
	return &fakeIntent{hs: hs, mxid: "@fastmailbot:example.org"}
}

func (hs *fakeHomeserver) SendBridgeStatus(ctx context.Context, state *status.BridgeState) error {
	return nil
}

func (hs *fakeHomeserver) SendMessageStatus(ctx context.Context, st *bridgev2.MessageStatus, evt *bridgev2.MessageStatusEventInfo) {
}

func (hs *fakeHomeserver) GenerateContentURI(ctx context.Context, mediaID networkid.MediaID) (id.ContentURIString, error) {
	return id.ContentURIString("mxc://example.org/" + string(mediaID)), nil
}

func (hs *fakeHomeserver) ParseContentURI(ctx context.Context, uri id.ContentURIString) (networkid.MediaID, error) {
	return networkid.MediaID(strings.TrimPrefix(string(uri), "mxc://example.org/")), nil
}

func (hs *fakeHomeserver) GetPowerLevels(ctx context.Context, roomID id.RoomID) (*event.PowerLevelsEventContent, error) {
	return &event.PowerLevelsEventContent{}, nil
}

// GetMembers has the user joined to every room, as after accepting the
// bridge's invite.
func (hs *fakeHomeserver) GetMembers(ctx context.Context, roomID id.RoomID) (map[id.UserID]*event.MemberEventContent, error) {
	return map[id.UserID]*event.MemberEventContent{"@me:example.org": {Membership: event.MembershipJoin}}, nil
}

func (hs *fakeHomeserver) GetMemberInfo(ctx context.Context, roomID id.RoomID, userID id.UserID) (*event.MemberEventContent, error) {
	return nil, nil
}

func (hs *fakeHomeserver) BatchSend(ctx context.Context, roomID id.RoomID, req *mautrix.ReqBeeperBatchSend, extras []*bridgev2.MatrixSendExtra) (*mautrix.RespBeeperBatchSend, error) {
	return nil, fmt.Errorf("fake homeserver: no batch send")
}

func (hs *fakeHomeserver) GenerateDeterministicRoomID(key networkid.PortalKey) id.RoomID { return "" }
func (hs *fakeHomeserver) GenerateDeterministicEventID(id.RoomID, networkid.PortalKey, networkid.MessageID, networkid.PartID) id.EventID {
	return ""
}
func (hs *fakeHomeserver) GenerateReactionEventID(id.RoomID, *database.Message, networkid.UserID, networkid.EmojiID) id.EventID {
	return ""
}
func (hs *fakeHomeserver) ServerName() string { return "example.org" }

type fakeIntent struct {
	hs           *fakeHomeserver
	mxid         id.UserID
	doublePuppet bool
}

func (fi *fakeIntent) GetMXID() id.UserID   { return fi.mxid }
func (fi *fakeIntent) IsDoublePuppet() bool { return fi.doublePuppet }

func (fi *fakeIntent) SendMessage(ctx context.Context, roomID id.RoomID, eventType event.Type, content *event.Content, extra *bridgev2.MatrixSendExtra) (*mautrix.RespSendEvent, error) {
	var ts time.Time
	if extra != nil {
		ts = extra.Timestamp
	}
	return &mautrix.RespSendEvent{EventID: fi.hs.record(roomID, fi.mxid, eventType, content, ts)}, nil
}

func (fi *fakeIntent) SendState(ctx context.Context, roomID id.RoomID, eventType event.Type, stateKey string, content *event.Content, ts time.Time) (*mautrix.RespSendEvent, error) {
	evtID := fi.hs.record(roomID, fi.mxid, eventType, content, ts)
	fi.hs.mu.Lock()
	fi.hs.events[len(fi.hs.events)-1].StateKey = stateKey
	fi.hs.mu.Unlock()
	return &mautrix.RespSendEvent{EventID: evtID}, nil
}

func (fi *fakeIntent) MarkRead(context.Context, id.RoomID, id.EventID, time.Time) error { return nil }
func (fi *fakeIntent) MarkUnread(context.Context, id.RoomID, bool) error                { return nil }
func (fi *fakeIntent) MarkTyping(context.Context, id.RoomID, bridgev2.TypingType, time.Duration) error {
	return nil
}
func (fi *fakeIntent) DownloadMedia(context.Context, id.ContentURIString, *event.EncryptedFileInfo) ([]byte, error) {
	return nil, fmt.Errorf("fake homeserver: no media")
}
func (fi *fakeIntent) DownloadMediaToFile(context.Context, id.ContentURIString, *event.EncryptedFileInfo, bool, func(*os.File) error) error {
	return fmt.Errorf("fake homeserver: no media")
}
func (fi *fakeIntent) UploadMedia(ctx context.Context, roomID id.RoomID, data []byte, fileName, mimeType string) (id.ContentURIString, *event.EncryptedFileInfo, error) {
	return id.ContentURIString("mxc://example.org/" + fileName), nil, nil
}
func (fi *fakeIntent) UploadMediaStream(context.Context, id.RoomID, int64, bool, bridgev2.FileStreamCallback) (id.ContentURIString, *event.EncryptedFileInfo, error) {
	return "", nil, fmt.Errorf("fake homeserver: no media streams")
}
func (fi *fakeIntent) SetDisplayName(context.Context, string) error              { return nil }
func (fi *fakeIntent) SetAvatarURL(context.Context, id.ContentURIString) error   { return nil }
func (fi *fakeIntent) SetExtraProfileMeta(context.Context, any) error            { return nil }
func (fi *fakeIntent) SetProfile(context.Context, any) error                     { return nil }
func (fi *fakeIntent) DeleteRoom(context.Context, id.RoomID, bool) error         { return nil }
func (fi *fakeIntent) EnsureInvited(context.Context, id.RoomID, id.UserID) error { return nil }
func (fi *fakeIntent) EnsureJoined(context.Context, id.RoomID, ...bridgev2.EnsureJoinedParams) error {
	return nil
}
func (fi *fakeIntent) TagRoom(context.Context, id.RoomID, event.RoomTag, bool) error { return nil }
func (fi *fakeIntent) MuteRoom(context.Context, id.RoomID, time.Time) error          { return nil }
func (fi *fakeIntent) GetEvent(context.Context, id.RoomID, id.EventID) (*event.Event, error) {
	return nil, mautrix.MNotFound
}

func (fi *fakeIntent) CreateRoom(ctx context.Context, req *mautrix.ReqCreateRoom) (id.RoomID, error) {
	if fi.hs.onCreateRoom != nil {
		fi.hs.onCreateRoom()
	}
	fi.hs.mu.Lock()
	defer fi.hs.mu.Unlock()
	roomID := id.RoomID(fmt.Sprintf("!room%d:example.org", len(fi.hs.rooms)+1))
	fi.hs.rooms = append(fi.hs.rooms, roomID)
	return roomID, nil
}

var (
	_ bridgev2.MatrixConnector = (*fakeHomeserver)(nil)
	_ bridgev2.MatrixAPI       = (*fakeIntent)(nil)
)

// gatedMail is a fakeMail whose Email/query waits while the gate is shut,
// standing in for a slow Fastmail.
type gatedMail struct {
	*fakeMail
	gate    chan struct{}
	waiting chan struct{}
}

func (g *gatedMail) shut() {
	g.gate = make(chan struct{})
	g.waiting = make(chan struct{}, 100)
}

func (g *gatedMail) open() { close(g.gate) }

func (g *gatedMail) QueryEmails(ctx context.Context, q jmap.EmailQuery) (*jmap.QueryResult, error) {
	if g.gate != nil {
		select {
		case g.waiting <- struct{}{}:
		default:
		}
		select {
		case <-g.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, fmt.Errorf("gatedMail: gate never opened")
		}
	}
	return g.fakeMail.QueryEmails(ctx, q)
}

// testBridge is a bridge with one Fastmail login for @me:example.org.
type testBridge struct {
	t     *testing.T
	br    *bridgev2.Bridge
	hs    *fakeHomeserver
	mail  *gatedMail
	login *bridgev2.UserLogin
	c     *EmailClient
	logs  *logLines
}

// logLines keeps the bridge's log messages, so a test can count them.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	return len(p), nil
}

func (l *logLines) dump(t *testing.T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		t.Log(strings.TrimSpace(line))
	}
}

func (l *logLines) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

func newTestBridge(t *testing.T, raw *dbutil.Database, configure func(*EmailConnector)) *testBridge {
	t.Helper()
	ctx := context.Background()
	if raw == nil {
		var err error
		raw, err = dbutil.NewWithDialect(":memory:", "sqlite3")
		if err != nil {
			t.Fatal(err)
		}
		raw.RawDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = raw.Close() })
	}
	fm := &gatedMail{fakeMail: newFakeMail()}
	ec := &EmailConnector{Config: Config{
		Backfill: BackfillConfig{InitialBatch: 50}, SendDelaySeconds: 60, PendingReaction: true,
		StripQuotes: true, StripSignatures: true, BridgeGroupThreads: true, MaxNewGroupRooms: 25,
		MinInlineImageKB: 10, SyncReadState: true, SyncFlagsAsPins: true, SyncDeletes: true,
		DefaultNotifications: NotificationsAll, SyncScope: SyncScopeVIPs, VIPGroup: "VIPs",
	}}
	ec.newMailAPI = func(string) MailAPI { return fm }
	if configure != nil {
		configure(ec)
	}
	logs := &logLines{}
	hs := &fakeHomeserver{}
	cfg := &bridgeconfig.BridgeConfig{
		CommandPrefix: "!fastmail",
		Permissions: bridgeconfig.PermissionConfig{
			"*": &bridgeconfig.Permissions{SendEvents: true, Commands: true, Login: true, DoublePuppet: true},
		},
		Backfill: bridgeconfig.BackfillConfig{Enabled: true, MaxInitialMessages: 50, MaxCatchupMessages: 500},
	}
	br := bridgev2.NewBridge("fastmail", raw, zerolog.New(logs).Level(zerolog.DebugLevel), cfg, hs, ec,
		func(*bridgev2.Bridge) bridgev2.CommandProcessor { return nil })
	bgCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	br.BackgroundCtx = bgCtx
	if err := br.DB.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ensureSchema(ctx, br.DB.Database); err != nil {
		t.Fatal(err)
	}
	user, err := br.GetUserByMXID(ctx, "@me:example.org")
	if err != nil {
		t.Fatal(err)
	}
	login, err := user.NewLogin(ctx, &database.UserLogin{
		ID: "u1", RemoteName: "me@example.org",
		Metadata: &UserLoginMetadata{Token: "tok", AccountID: "u1"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := login.Client.(*EmailClient)
	c.saveLogin = func(context.Context) {}
	if err = c.refreshAccount(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			logs.dump(t)
		}
	})
	return &testBridge{t: t, br: br, hs: hs, mail: fm, login: login, c: c, logs: logs}
}
