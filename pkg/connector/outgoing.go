package connector

// Matrix to email (rulings 5, 5a, 6, 8, 20, 21). Messages wait in a
// per-room cooldown and go out together as one email when it ends. While
// waiting each message has its own database row with a pending: id, so
// edits and deletes find it. The newest waiting message carries the bridge
// bot's ⏳, 📤 (send now) and ❌ (cancel), and the room's pending state
// event lists the waiting messages and when they go out. When the email is
// sent the rows take the email's id and each message gets its success
// status, which is what bridgev2 turns into the delivery receipt.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

var (
	_ bridgev2.EditHandlingNetworkAPI      = (*EmailClient)(nil)
	_ bridgev2.RedactionHandlingNetworkAPI = (*EmailClient)(nil)
	_ bridgev2.ReactionHandlingNetworkAPI  = (*EmailClient)(nil)
)

var (
	errEditAfterSend = bridgev2.WrapErrorInStatus(errors.New("this email has already been sent, so the edit was not sent")).
				WithErrorReason(event.MessageStatusUnsupported).WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage()
	// errCancelled fails a cancelled message without bridgev2's notice:
	// the cancel posts its own, with the text that was not sent.
	errCancelled = bridgev2.WrapErrorInStatus(errors.New("cancelled, not sent")).
			WithStatus(event.MessageStatusFail).WithMessage("Cancelled").WithIsCertain(true).WithSendNotice(false)
	// errControlUsed answers a 📤 or ❌ that sent or cancelled a waiting
	// email. The bot redacts the reaction, so nothing is stored for it.
	// Its status is success: the reaction did its job.
	errControlUsed = bridgev2.MessageStatus{
		Status: event.MessageStatusSuccess, IsCertain: true, Step: status.MsgStepRemote,
		InternalError: errors.New("the reaction sent or cancelled a waiting email and was removed"),
	}
)

// The bridge bot's reactions on a waiting email's newest message. Anyone
// else's 📤 or ❌ on a message of a waiting email sends or cancels it.
const (
	pendingReaction = "⏳"
	sendNowReaction = "📤"
	cancelReaction  = "❌"
)

var waitingReactions = []string{pendingReaction, sendNowReaction, cancelReaction}

// pendingStateType tells clients a room has an email waiting:
// {"send_at": <ms>, "events": [...]}, or {} when nothing waits.
var pendingStateType = event.Type{Type: "net.graysons.email.pending", Class: event.StateEventType}

// outbox is the Matrix side of sending: the bot's reactions and notices,
// message statuses, media downloads and the bridge bot's state events and
// pins.
type outbox interface {
	react(ctx context.Context, roomID id.RoomID, target id.EventID, key string) id.EventID
	unreact(ctx context.Context, roomID id.RoomID, reaction id.EventID)
	notice(ctx context.Context, roomID id.RoomID, content *event.MessageEventContent) error
	status(ctx context.Context, roomID id.RoomID, row *database.Message, err error)
	download(ctx context.Context, uri id.ContentURIString, file *event.EncryptedFileInfo) ([]byte, error)
	state(ctx context.Context, roomID id.RoomID, evtType event.Type, content json.RawMessage) error
	pin(ctx context.Context, room networkid.PortalKey, target id.EventID, pinned bool) error
	roomHasContent(ctx context.Context, roomID id.RoomID) (bool, error)
	roomName(ctx context.Context, roomID id.RoomID) (string, error)
	deletePortals(ctx context.Context, portals []*database.Portal)
	redact(ctx context.Context, roomID id.RoomID, evt id.EventID, reason string)
	leave(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string)
}

type bridgeOutbox struct{ br func() *bridgev2.Bridge }

func (o bridgeOutbox) react(ctx context.Context, roomID id.RoomID, target id.EventID, key string) id.EventID {
	resp, err := o.br().Bot.SendMessage(ctx, roomID, event.EventReaction, &event.Content{
		Parsed: &event.ReactionEventContent{RelatesTo: event.RelatesTo{Type: event.RelAnnotation, EventID: target, Key: key}},
	}, nil)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Str("key", key).Msg("Failed to add a waiting-message reaction")
		return ""
	}
	return resp.EventID
}

func (o bridgeOutbox) unreact(ctx context.Context, roomID id.RoomID, reaction id.EventID) {
	if reaction == "" {
		return
	}
	_, err := o.br().Bot.SendMessage(ctx, roomID, event.EventRedaction, &event.Content{
		Parsed: &event.RedactionEventContent{Redacts: reaction},
	}, nil)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to remove a waiting-message reaction")
	}
}

// notice posts an m.notice from the bridge bot.
func (o bridgeOutbox) notice(ctx context.Context, roomID id.RoomID, content *event.MessageEventContent) error {
	_, err := o.br().Bot.SendMessage(ctx, roomID, event.EventMessage, &event.Content{Parsed: content}, nil)
	return err
}

func (o bridgeOutbox) status(ctx context.Context, roomID id.RoomID, row *database.Message, err error) {
	ms := &bridgev2.MessageStatus{Status: event.MessageStatusSuccess, Step: status.MsgStepRemote, IsCertain: true}
	if err != nil {
		wrapped := bridgev2.WrapErrorInStatus(err).WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage()
		var custom bridgev2.MessageStatus
		if errors.As(err, &custom) {
			wrapped = custom
		}
		ms = &wrapped
	}
	o.br().Matrix.SendMessageStatus(ctx, ms, &bridgev2.MessageStatusEventInfo{
		RoomID:        roomID,
		SourceEventID: row.MXID,
		EventType:     event.EventMessage,
		Sender:        row.SenderMXID,
	})
}

// roomName reads a room's m.room.name as the bridge bot sees it.
func (o bridgeOutbox) roomName(ctx context.Context, roomID id.RoomID) (string, error) {
	mx, ok := o.br().Matrix.(bridgev2.MatrixConnectorWithArbitraryRoomState)
	if !ok {
		return "", errors.New("the Matrix connector cannot read room state")
	}
	evt, err := mx.GetStateEvent(ctx, roomID, event.StateRoomName, "")
	if err != nil {
		return "", err
	}
	if evt == nil {
		return "", nil
	}
	_ = evt.Content.ParseRaw(evt.Type)
	if c := evt.Content.AsRoomName(); c != nil {
		return c.Name, nil
	}
	return "", nil
}

func (o bridgeOutbox) download(ctx context.Context, uri id.ContentURIString, file *event.EncryptedFileInfo) ([]byte, error) {
	return o.br().Bot.DownloadMedia(ctx, uri, file)
}

// pendingQueue holds each room's waiting messages until its cooldown ends.
type pendingQueue struct {
	c       *EmailClient
	lock    sync.Mutex
	batches map[networkid.PortalKey]*pendingBatch
	delay   func() time.Duration
	ctx     context.Context
	// stateLock keeps pending state events in order, so the last one a
	// room gets describes its queue as it is.
	stateLock sync.Mutex
}

type pendingBatch struct {
	portal *bridgev2.Portal
	rows   []*database.Message
	timer  *time.Timer
	gen    int
	sendAt time.Time
	// marked is the row carrying the bot's ⏳, 📤 and ❌: the newest, so a
	// waiting email has one set.
	marked *database.Message
}

func newPendingQueue(c *EmailClient) *pendingQueue {
	return &pendingQueue{
		c:       c,
		batches: map[networkid.PortalKey]*pendingBatch{},
		delay:   func() time.Duration { return c.Main.Config.SendDelay() },
		ctx:     context.Background(),
	}
}

func pendingOf(row *database.Message) *PendingPart {
	if meta, ok := row.Metadata.(*MessageMetadata); ok {
		return meta.Pending
	}
	return nil
}

// takeReactions empties a waiting message's record of the bot's reactions
// and returns what it held, for unmark.
func takeReactions(p *PendingPart) []id.EventID {
	if p == nil {
		return nil
	}
	ids := p.Reactions
	if p.Reaction != "" {
		ids = append(ids, p.Reaction)
	}
	p.Reactions, p.Reaction = nil, ""
	return ids
}

// markWaiting puts the bot's ⏳, 📤 and ❌ on a waiting message, when
// pending_reaction is on.
func (c *EmailClient) markWaiting(ctx context.Context, roomID id.RoomID, target id.EventID) []id.EventID {
	if !c.Main.Config.PendingReaction {
		return nil
	}
	var ids []id.EventID
	for _, key := range waitingReactions {
		if r := c.out.react(ctx, roomID, target, key); r != "" {
			ids = append(ids, r)
		}
	}
	return ids
}

// unmark redacts the bot's reactions. Users' own reactions are left alone.
func (c *EmailClient) unmark(ctx context.Context, roomID id.RoomID, ids []id.EventID) {
	for _, r := range ids {
		c.out.unreact(ctx, roomID, r)
	}
}

// saveRow writes a waiting row back after its reactions changed. Called
// with the lock held and the row's batch still queued, so it cannot
// overwrite the row of an email being sent.
func (q *pendingQueue) saveRow(ctx context.Context, row *database.Message) {
	if row.RowID == 0 || q.c.Main.Bridge == nil || q.c.Main.Bridge.DB == nil {
		return
	}
	if err := q.c.Main.Bridge.DB.Message.Update(ctx, row); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to save waiting message")
	}
}

// arm restarts the batch's cooldown. Called with the lock held.
func (q *pendingQueue) arm(key networkid.PortalKey, b *pendingBatch) {
	if b.timer != nil {
		b.timer.Stop()
	}
	b.gen++
	gen := b.gen
	d := q.delay()
	b.sendAt = time.Now().Add(d)
	b.timer = time.AfterFunc(d, func() { q.fire(key, gen) })
}

// add queues a waiting message and restarts the room's cooldown. A row that
// already carries the bot's reactions becomes the batch's marked row, and
// the set on the previous one is removed.
func (q *pendingQueue) add(ctx context.Context, portal *bridgev2.Portal, row *database.Message) {
	q.lock.Lock()
	b := q.batches[portal.PortalKey]
	if b == nil {
		b = &pendingBatch{portal: portal}
		q.batches[portal.PortalKey] = b
	}
	b.rows = append(b.rows, row)
	var stale []id.EventID
	if p := pendingOf(row); p != nil && len(p.Reactions) > 0 {
		if prev := b.marked; prev != nil && prev != row {
			stale = takeReactions(pendingOf(prev))
			q.saveRow(ctx, prev)
		}
		b.marked = row
	}
	q.arm(portal.PortalKey, b)
	q.lock.Unlock()
	q.c.unmark(ctx, portal.MXID, stale)
	q.publish(ctx, portal)
}

// take removes a room's batch so exactly one caller sends or cancels it.
func (q *pendingQueue) take(key networkid.PortalKey, gen int) *pendingBatch {
	q.lock.Lock()
	defer q.lock.Unlock()
	b := q.batches[key]
	if b == nil || (gen >= 0 && b.gen != gen) {
		return nil
	}
	delete(q.batches, key)
	if b.timer != nil {
		b.timer.Stop()
	}
	return b
}

func (q *pendingQueue) fire(key networkid.PortalKey, gen int) {
	if b := q.take(key, gen); b != nil {
		q.c.sendBatch(q.ctx, b.portal, b.rows)
	}
}

// waitingIn finds the room whose waiting email holds an event.
func (q *pendingQueue) waitingIn(mxid id.EventID) (networkid.PortalKey, bool) {
	q.lock.Lock()
	defer q.lock.Unlock()
	key, b, _ := q.find(mxid)
	return key, b != nil
}

// sendNow ends a room's cooldown at once (📤 or the send-now command).
func (q *pendingQueue) sendNow(ctx context.Context, key networkid.PortalKey) bool {
	b := q.take(key, -1)
	if b == nil {
		return false
	}
	q.c.sendBatch(ctx, b.portal, b.rows)
	return true
}

// cancel drops a room's waiting email (❌ or the cancel command), says so
// in the room and returns how many messages it held.
func (q *pendingQueue) cancel(ctx context.Context, key networkid.PortalKey) int {
	b := q.take(key, -1)
	if b == nil {
		return 0
	}
	var parts []*PendingPart
	for _, row := range b.rows {
		if p := pendingOf(row); p != nil {
			parts = append(parts, p)
		}
		q.c.dropPending(ctx, b.portal, row, errCancelled)
	}
	if err := q.c.out.notice(ctx, b.portal.MXID, cancelledNotice(parts)); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to post the cancelled notice")
	}
	q.publish(ctx, b.portal)
	return len(b.rows)
}

// cancelledNotice is the bot's m.notice for a cancelled email: its text in
// a code block and the names of its files below.
func cancelledNotice(parts []*PendingPart) *event.MessageEventContent {
	var lines, files []string
	for _, p := range parts {
		if p.FileURL != "" && p.FileName != "" {
			files = append(files, p.FileName)
		}
		if p.Text == "" {
			continue
		}
		if p.MsgType == event.MsgEmote {
			lines = append(lines, "* "+p.Text)
		} else {
			lines = append(lines, p.Text)
		}
	}
	text := strings.Join(lines, "\n")
	body, htm := "Cancelled. Not sent.", "<p>Cancelled. Not sent.</p>"
	if text != "" {
		fence := "```"
		for strings.Contains(text, fence) {
			fence += "`"
		}
		body += "\n" + fence + "\n" + text + "\n" + fence
		htm += "<pre><code>" + html.EscapeString(text) + "</code></pre>"
	}
	if len(files) > 0 {
		htm += "<ul>"
		for _, f := range files {
			body += "\n- " + f
			htm += "<li>" + html.EscapeString(f) + "</li>"
		}
		htm += "</ul>"
	}
	return &event.MessageEventContent{MsgType: event.MsgNotice, Body: body, Format: event.FormatHTML, FormattedBody: htm}
}

func (q *pendingQueue) find(mxid id.EventID) (networkid.PortalKey, *pendingBatch, int) {
	for key, b := range q.batches {
		for i, row := range b.rows {
			if row.MXID == mxid {
				return key, b, i
			}
		}
	}
	return networkid.PortalKey{}, nil, -1
}

// update replaces a waiting message's content after an edit and restarts
// the cooldown. The new part keeps the queued row's record of the bot's
// reactions. False means the message is no longer waiting.
func (q *pendingQueue) update(ctx context.Context, portal *bridgev2.Portal, mxid id.EventID, part *PendingPart) bool {
	q.lock.Lock()
	key, b, i := q.find(mxid)
	if b == nil {
		q.lock.Unlock()
		return false
	}
	meta := b.rows[i].Metadata.(*MessageMetadata)
	if meta.Pending != nil {
		part.Reactions, part.Reaction = meta.Pending.Reactions, meta.Pending.Reaction
	}
	meta.Pending = part
	q.arm(key, b)
	q.lock.Unlock()
	q.publish(ctx, portal)
	return true
}

// remove takes a deleted message out of its waiting email; the email is
// dropped when nothing is left in it. When the message carried the bot's
// reactions, the newest one left gets them.
func (q *pendingQueue) remove(ctx context.Context, mxid id.EventID) bool {
	q.lock.Lock()
	key, b, i := q.find(mxid)
	if b == nil {
		q.lock.Unlock()
		return false
	}
	row := b.rows[i]
	b.rows = append(b.rows[:i], b.rows[i+1:]...)
	stale := takeReactions(pendingOf(row))
	var newest *database.Message
	if b.marked == row {
		b.marked = nil
		if len(b.rows) > 0 {
			newest = b.rows[len(b.rows)-1]
		}
	}
	if len(b.rows) == 0 {
		b.timer.Stop()
		delete(q.batches, key)
	} else {
		q.arm(key, b)
	}
	q.lock.Unlock()
	q.c.unmark(ctx, b.portal.MXID, stale)
	if newest != nil {
		q.remark(ctx, key, b, newest)
	}
	q.publish(ctx, b.portal)
	return true
}

// remark gives the bot's reactions to a batch's newest row after the
// marked row was deleted. The set is removed again if the batch was sent,
// cancelled or grew in the meantime.
func (q *pendingQueue) remark(ctx context.Context, key networkid.PortalKey, b *pendingBatch, row *database.Message) {
	ids := q.c.markWaiting(ctx, b.portal.MXID, row.MXID)
	if len(ids) == 0 {
		return
	}
	q.lock.Lock()
	if q.batches[key] == b && b.marked == nil && b.rows[len(b.rows)-1] == row {
		if p := pendingOf(row); p != nil {
			p.Reactions = ids
			b.marked = row
			ids = nil
			q.saveRow(ctx, row)
		}
	}
	q.lock.Unlock()
	q.c.unmark(ctx, b.portal.MXID, ids)
}

// publish writes a room's pending state event: when its waiting email goes
// out and which events it holds, or {} when nothing is waiting.
func (q *pendingQueue) publish(ctx context.Context, portal *bridgev2.Portal) {
	if portal == nil || portal.MXID == "" {
		return
	}
	q.stateLock.Lock()
	defer q.stateLock.Unlock()
	content := json.RawMessage(`{}`)
	q.lock.Lock()
	if b := q.batches[portal.PortalKey]; b != nil {
		view := pendingStateView{SendAt: b.sendAt.UnixMilli(), Events: make([]id.EventID, 0, len(b.rows))}
		for _, row := range b.rows {
			view.Events = append(view.Events, row.MXID)
		}
		content, _ = json.Marshal(view)
	}
	q.lock.Unlock()
	if err := q.c.out.state(ctx, portal.MXID, pendingStateType, content); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to publish the room's pending state")
	}
}

type pendingStateView struct {
	SendAt int64        `json:"send_at"`
	Events []id.EventID `json:"events"`
}

func (q *pendingQueue) stopTimers() {
	q.lock.Lock()
	defer q.lock.Unlock()
	for key, b := range q.batches {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(q.batches, key)
	}
}

// restore picks waiting messages back up after a restart; their cooldown
// starts again. The bot's reactions recorded on them are removed and a new
// set goes on each room's newest waiting message, so a set left half moved
// by the restart does not stay behind.
func (q *pendingQueue) restore(ctx context.Context) {
	q.ctx = ctx
	br := q.c.Main.Bridge
	if br == nil || br.DB == nil {
		return
	}
	log := zerolog.Ctx(ctx)
	rows, err := br.DB.Database.Query(ctx,
		`SELECT rowid FROM message WHERE bridge_id=$1 AND room_receiver=$2 AND id LIKE 'pending:%' ORDER BY timestamp`,
		br.ID, q.c.UserLogin.ID)
	if err != nil {
		log.Err(err).Msg("Failed to load waiting messages")
		return
	}
	var rowIDs []int64
	for rows.Next() {
		var rowID int64
		if rows.Scan(&rowID) == nil {
			rowIDs = append(rowIDs, rowID)
		}
	}
	_ = rows.Close()
	type roomRows struct {
		portal *bridgev2.Portal
		rows   []*database.Message
	}
	var order []networkid.PortalKey
	byRoom := map[networkid.PortalKey]*roomRows{}
	for _, rowID := range rowIDs {
		msg, err := br.DB.Message.GetByRowID(ctx, rowID)
		if err != nil || msg == nil || pendingOf(msg) == nil {
			continue
		}
		room := byRoom[msg.Room]
		if room == nil {
			portal := q.c.existingPortal(ctx, msg.Room)
			if portal == nil || portal.MXID == "" {
				continue
			}
			room = &roomRows{portal: portal}
			byRoom[msg.Room] = room
			order = append(order, msg.Room)
		}
		room.rows = append(room.rows, msg)
	}
	for _, key := range order {
		room := byRoom[key]
		for _, row := range room.rows {
			q.c.unmark(ctx, room.portal.MXID, takeReactions(pendingOf(row)))
		}
		newest := room.rows[len(room.rows)-1]
		pendingOf(newest).Reactions = q.c.markWaiting(ctx, room.portal.MXID, newest.MXID)
		for _, row := range room.rows {
			if err := br.DB.Message.Update(ctx, row); err != nil {
				log.Warn().Err(err).Msg("Failed to save restored waiting message")
			}
			q.add(ctx, room.portal, row)
		}
	}
	if len(rowIDs) > 0 {
		log.Info().Int("count", len(rowIDs)).Msg("Restored waiting messages")
	}
}

func pendingFromMatrix(msg *bridgev2.MatrixMessage) *PendingPart {
	content := msg.Content
	p := &PendingPart{MsgType: content.MsgType, Text: content.Body, Sender: msg.Event.Sender}
	if content.Format == event.FormatHTML {
		p.HTML = content.FormattedBody
	}
	switch content.MsgType {
	case event.MsgImage, event.MsgFile, event.MsgVideo, event.MsgAudio:
		p.FileURL = content.URL
		p.File = content.File
		if content.File != nil {
			p.FileURL = content.File.URL
		}
		if content.Info != nil {
			p.MimeType = content.Info.MimeType
		}
		p.FileName = content.FileName
		if p.FileName == "" || p.FileName == content.Body {
			// No caption: the body is the file name.
			p.FileName = content.Body
			p.Text, p.HTML = "", ""
		}
	}
	if msg.Event != nil {
		if s, ok := msg.Event.Content.Raw[subjectKey].(string); ok {
			p.Subject = strings.TrimSpace(s)
		}
	}
	if msg.ReplyTo != nil && !isPendingMessageID(msg.ReplyTo.ID) {
		p.ReplyTo = string(msg.ReplyTo.ID)
	}
	return p
}

func (c *EmailClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	part := pendingFromMatrix(msg)
	row := &database.Message{
		ID:         pendingMessageID(string(msg.Event.ID)),
		MXID:       msg.Event.ID,
		Room:       msg.Portal.PortalKey,
		SenderID:   c.GetUserID(),
		SenderMXID: msg.Event.Sender,
		Timestamp:  time.UnixMilli(msg.Event.Timestamp),
		Metadata:   &MessageMetadata{FromMe: true, Pending: part},
	}
	if c.pending.delay() <= 0 {
		if err := c.sendRows(ctx, msg.Portal, []*database.Message{row}); err != nil {
			return nil, err
		}
		return &bridgev2.MatrixMessageResponse{DB: row}, nil
	}
	db := c.Main.Bridge.DB.Message
	if err := db.Insert(ctx, row); err != nil {
		return nil, fmt.Errorf("failed to save waiting message: %w", err)
	}
	// The reactions go on before the row is queued, so a send that ends
	// the cooldown at once still finds them to remove.
	if part.Reactions = c.markWaiting(ctx, msg.Portal.MXID, msg.Event.ID); len(part.Reactions) > 0 {
		if err := db.Update(ctx, row); err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to save the waiting message's reaction ids")
		}
	}
	c.pending.add(ctx, msg.Portal, row)
	return &bridgev2.MatrixMessageResponse{DB: row, Pending: true}, nil
}

// sendBatch sends a room's waiting messages, reports the outcome on each
// and clears the room's pending state.
func (c *EmailClient) sendBatch(ctx context.Context, portal *bridgev2.Portal, rows []*database.Message) {
	if err := c.sendRows(ctx, portal, rows); err != nil {
		zerolog.Ctx(ctx).Err(err).Str("portal_id", string(portal.ID)).Msg("Failed to send email")
		for _, row := range rows {
			c.dropPending(ctx, portal, row, err)
		}
	}
	c.pending.publish(ctx, portal)
}

// dropPending ends a waiting message without sending it.
func (c *EmailClient) dropPending(ctx context.Context, portal *bridgev2.Portal, row *database.Message, reason error) {
	c.unmark(ctx, portal.MXID, takeReactions(pendingOf(row)))
	c.out.status(ctx, portal.MXID, row, reason)
	if row.RowID != 0 {
		if err := c.Main.Bridge.DB.Message.Delete(ctx, row.RowID); err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to delete waiting message")
		}
	}
}

// sendRows sends rows as one email and turns them into its parts.
func (c *EmailClient) sendRows(ctx context.Context, portal *bridgev2.Portal, rows []*database.Message) error {
	var parts []*PendingPart
	for _, row := range rows {
		parts = append(parts, pendingOf(row))
	}
	pm := portal.Metadata.(*PortalMetadata)
	subject := ""
	replyTo := ""
	for _, p := range parts {
		if subject == "" {
			subject = p.Subject
		}
		if replyTo == "" {
			replyTo = p.ReplyTo
		}
	}
	usedNextSubject := false
	if subject == "" && replyTo == "" && pm.NextSubject != "" {
		subject = pm.NextSubject
		usedNextSubject = true
	}
	var base *MessageMetadata
	baseID := ""
	if replyTo != "" {
		if base = c.emailMeta(ctx, replyTo); base != nil {
			baseID = replyTo
		}
	}
	if base == nil && subject == "" {
		base, baseID = c.latestEmail(ctx, portal)
	}
	draft, err := c.composeDraft(ctx, portal, base, subject)
	if err != nil {
		return err
	}
	if err = c.fillBody(ctx, draft, parts); err != nil {
		return err
	}
	if draft.InReplyTo != nil && c.quoteReplies() {
		c.appendQuote(ctx, draft, baseID)
	}
	res, err := c.submit(ctx, portal, draft)
	if err != nil {
		return err
	}
	if usedNextSubject {
		pm.NextSubject = ""
		if portal.Bridge != nil {
			if err := portal.Save(ctx); err != nil {
				zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to save portal")
			}
		}
	}
	sent := sentMetadata(draft, res)
	for i, row := range rows {
		p := pendingOf(row)
		row.ID = makeMessageID(res.EmailID)
		row.PartID = partText
		if i > 0 {
			row.PartID = matrixPartID(string(row.MXID))
		}
		meta := *sent
		row.Metadata = &meta
		c.unmark(ctx, portal.MXID, takeReactions(p))
		if row.RowID != 0 {
			if err := c.Main.Bridge.DB.Message.Update(ctx, row); err != nil {
				zerolog.Ctx(ctx).Err(err).Msg("Failed to update sent message")
			}
			c.out.status(ctx, portal.MXID, row, nil)
		}
	}
	return nil
}

func sentMetadata(d *jmap.Draft, res *jmap.SendResult) *MessageMetadata {
	meta := &MessageMetadata{
		ThreadID:   res.ThreadID,
		MessageID:  d.MessageID,
		References: d.References,
		Subject:    d.Subject,
		From:       d.From.Email,
		FromMe:     true,
		Seen:       true,
	}
	for _, a := range d.To {
		meta.To = append(meta.To, a.Email)
	}
	for _, a := range d.CC {
		meta.CC = append(meta.CC, a.Email)
	}
	return meta
}

// submit sends a draft. The send lock keeps the push handler from bridging
// the email's own copy in Sent before its id is known.
// Its thread is recorded as the room's, so replies come back to it.
func (c *EmailClient) submit(ctx context.Context, portal *bridgev2.Portal, d *jmap.Draft) (*jmap.SendResult, error) {
	res, err := c.submitDraft(ctx, d)
	if err != nil {
		return nil, err
	}
	c.claimEmail(ctx, res.EmailID, portal.ID)
	if c.selfAddress(portal.ID) != "" && d.MessageID != "" {
		// The copy delivered back to the inbox is not bridged a second time.
		if _, err := c.store.claimCopy(ctx, d.MessageID, res.EmailID); err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to record the note to self's copy")
		}
	}
	if res.ThreadID != "" {
		if err := c.store.putThread(ctx, res.ThreadID, portal.ID); err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to record thread")
		}
	}
	return res, nil
}

func (c *EmailClient) submitDraft(ctx context.Context, d *jmap.Draft) (*jmap.SendResult, error) {
	d.DraftsMailboxID = c.mailbox("drafts")
	d.SentMailboxID = c.mailbox("sent")
	c.sendLock.Lock()
	defer c.sendLock.Unlock()
	res, err := c.API.SendEmail(ctx, d)
	if err != nil {
		return nil, err
	}
	c.sentIDs[res.EmailID] = nowFunc()
	return res, nil
}

// emailMeta finds a bridged email's metadata by email id.
func (c *EmailClient) emailMeta(ctx context.Context, emailID string) *MessageMetadata {
	row, err := c.Main.Bridge.DB.Message.GetFirstPartByID(ctx, c.UserLogin.ID, makeMessageID(emailID))
	if err != nil || row == nil {
		return nil
	}
	meta, _ := row.Metadata.(*MessageMetadata)
	if meta == nil || meta.MessageID == "" {
		return nil
	}
	return meta
}

// latestEmail is the newest email in a room, the thread a plain message
// continues (ruling 5), and its JMAP id.
func (c *EmailClient) latestEmail(ctx context.Context, portal *bridgev2.Portal) (*MessageMetadata, string) {
	rows, err := c.Main.Bridge.DB.Message.GetLastNInPortal(ctx, portal.PortalKey, 50)
	if err != nil {
		return nil, ""
	}
	for _, row := range rows {
		if meta, ok := row.Metadata.(*MessageMetadata); ok && meta.MessageID != "" && meta.Pending == nil {
			return meta, string(row.ID)
		}
	}
	return nil, ""
}

func reSubject(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if len(t) >= 3 && strings.EqualFold(t[:3], "re:") {
		return t
	}
	return "Re: " + t
}

// sendingIdentityFor applies ruling 6: the chat's chosen address, else the
// address they last wrote to, else the default identity. base is the email
// being answered, if any.
func (c *EmailClient) sendingIdentityFor(pm *PortalMetadata, base *MessageMetadata) (*jmap.Identity, string) {
	ids := c.getIdentities()
	candidates := []string{pm.Chosen}
	if base != nil {
		if base.FromMe {
			candidates = append(candidates, base.From)
		} else {
			for _, a := range append(append([]string{}, base.To...), base.CC...) {
				if c.isMine(a) {
					candidates = append(candidates, a)
					break
				}
			}
		}
	}
	candidates = append(candidates, pm.Addressed)
	for _, a := range candidates {
		if a == "" {
			continue
		}
		if ident := identityFor(ids, a); ident != nil {
			return ident, normalizeAddress(a)
		}
	}
	def := c.defaultIdentity()
	if def == nil {
		return &jmap.Identity{}, ""
	}
	return def, def.Email
}

func (c *EmailClient) sendingIdentity(pm *PortalMetadata) (*jmap.Identity, string) {
	return c.sendingIdentityFor(pm, nil)
}

func newMessageID(from string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	domain := "fastmail.bridge"
	if _, d, ok := strings.Cut(from, "@"); ok && d != "" {
		domain = d
	}
	return hex.EncodeToString(b) + "@" + domain
}

func addrs(list []string) []jmap.EmailAddress {
	var out []jmap.EmailAddress
	for _, a := range list {
		out = append(out, jmap.EmailAddress{Email: a})
	}
	return out
}

// composeDraft sets the recipients, sender and threading of an email to a
// room. base is the email it answers; nil with a subject starts a thread.
func (c *EmailClient) composeDraft(ctx context.Context, portal *bridgev2.Portal, base *MessageMetadata, subject string) (*jmap.Draft, error) {
	pm := portal.Metadata.(*PortalMetadata)
	ident, from := c.sendingIdentityFor(pm, base)
	d := &jmap.Draft{IdentityID: ident.ID, From: jmap.EmailAddress{Name: ident.Name, Email: from}}
	d.MessageID = newMessageID(from)
	var to, cc []string
	seen := map[string]bool{}
	addTo := func(list *[]string, a string) {
		a = normalizeAddress(a)
		if a == "" || seen[a] || c.isMine(a) {
			return
		}
		seen[a] = true
		*list = append(*list, a)
	}
	if base != nil {
		d.Subject = reSubject(base.Subject)
		d.InReplyTo = []string{base.MessageID}
		refs := append(append([]string{}, base.References...), base.MessageID)
		if len(refs) > 20 {
			refs = append(refs[:1], refs[len(refs)-19:]...)
		}
		d.References = refs
		if pm.Kind == portalKindGroup {
			addTo(&to, base.From)
			for _, a := range base.To {
				addTo(&to, a)
			}
			for _, a := range base.CC {
				addTo(&cc, a)
			}
		} else if !base.FromMe {
			addTo(&to, base.From)
		} else {
			for _, a := range append(append([]string{}, base.To...), base.CC...) {
				if p, _ := c.store.portalForAddress(ctx, normalizeAddress(a)); p == portal.ID {
					addTo(&to, a)
				}
			}
		}
	}
	if subject != "" {
		d.Subject = subject
		d.InReplyTo, d.References = nil, nil
	}
	if len(to) == 0 {
		if pm.Kind == portalKindGroup {
			people := pm.People
			if len(people) == 0 {
				people, _ = c.store.groupPeople(ctx, portal.ID)
			}
			for _, key := range people {
				addTo(&to, c.personFromKey(key).primary())
			}
		} else {
			addTo(&to, pm.TheirLast)
			if len(to) == 0 {
				rows, err := c.store.addresses(ctx, portal.ID)
				if err != nil {
					return nil, err
				}
				if len(rows) > 0 {
					addTo(&to, rows[0].Address)
				}
			}
		}
	}
	if self := c.selfAddress(portal.ID); self != "" {
		// A note-to-self room writes to its own address alone, which the
		// rules above leave out as the user's.
		to, cc = []string{self}, nil
	}
	if len(to) == 0 {
		return nil, errors.New("this chat has no email address to send to")
	}
	d.To, d.CC = addrs(to), addrs(cc)
	return d, nil
}

// fillBody joins the waiting messages into the email body, one line each,
// and attaches their files.
func (c *EmailClient) fillBody(ctx context.Context, d *jmap.Draft, parts []*PendingPart) error {
	var text, htm []string
	for _, p := range parts {
		if p.FileURL != "" {
			data, err := c.out.download(ctx, p.FileURL, p.File)
			if err != nil {
				return fmt.Errorf("failed to download %s: %w", p.FileName, err)
			}
			mime := p.MimeType
			if mime == "" {
				mime = "application/octet-stream"
			}
			blob, err := c.API.Upload(ctx, data, mime)
			if err != nil {
				return fmt.Errorf("failed to upload %s: %w", p.FileName, err)
			}
			d.Attachments = append(d.Attachments, jmap.DraftAttachment{BlobID: blob, Type: mime, Name: p.FileName})
		}
		if p.Text == "" {
			continue
		}
		body := p.Text
		if p.MsgType == event.MsgEmote {
			body = "* " + body
		}
		text = append(text, body)
		if p.HTML != "" && p.MsgType != event.MsgEmote {
			htm = append(htm, p.HTML)
		} else {
			htm = append(htm, strings.ReplaceAll(html.EscapeString(body), "\n", "<br>"))
		}
	}
	d.TextBody = strings.Join(text, "\n")
	d.HTMLBody = "<div>" + strings.Join(htm, "<br>") + "</div>"
	return nil
}

func (c *EmailClient) HandleMatrixEdit(ctx context.Context, msg *bridgev2.MatrixEdit) error {
	meta, _ := msg.EditTarget.Metadata.(*MessageMetadata)
	if meta == nil {
		return errEditAfterSend
	}
	if meta.Pending != nil {
		np := *meta.Pending
		np.Text, np.HTML = msg.Content.Body, ""
		if msg.Content.Format == event.FormatHTML {
			np.HTML = msg.Content.FormattedBody
		}
		if np.FileURL != "" && np.Text == np.FileName {
			np.Text, np.HTML = "", ""
		}
		if c.pending.update(ctx, msg.Portal, msg.EditTarget.MXID, &np) {
			meta.Pending = &np
			return nil
		}
		// Sent while the edit was on its way.
		meta = c.emailMeta(ctx, string(msg.EditTarget.ID))
		if meta == nil {
			return errEditAfterSend
		}
	}
	if !c.Main.Config.SendCorrections || meta.MessageID == "" {
		return errEditAfterSend
	}
	d, err := c.composeDraft(ctx, msg.Portal, meta, "")
	if err != nil {
		return err
	}
	if err = c.fillBody(ctx, d, []*PendingPart{{MsgType: event.MsgText, Text: "Correction: " + msg.Content.Body}}); err != nil {
		return err
	}
	_, err = c.submit(ctx, msg.Portal, d)
	return err
}

func (c *EmailClient) HandleMatrixMessageRemove(ctx context.Context, msg *bridgev2.MatrixMessageRemove) error {
	target := msg.TargetMessage
	if isPendingMessageID(target.ID) {
		c.pending.remove(ctx, target.MXID)
		return nil
	}
	if !c.Main.Config.SyncDeletes {
		return nil
	}
	if target.PartID != partText && !strings.HasPrefix(string(target.PartID), "mx:") {
		// An attachment or the original file of an email: the email stays.
		return nil
	}
	return c.trashEmail(ctx, string(target.ID))
}

// trashEmail moves an email to Fastmail's Trash (ruling 12).
func (c *EmailClient) trashEmail(ctx context.Context, emailID string) error {
	trash := c.mailbox("trash")
	if trash == "" {
		return errors.New("no Trash mailbox")
	}
	notUpdated, err := c.API.UpdateEmails(ctx, map[string]jmap.PatchObject{
		emailID: {"mailboxIds": map[string]bool{trash: true}},
	})
	if err != nil {
		return err
	}
	if e := notUpdated[emailID]; e != nil {
		return fmt.Errorf("Fastmail refused to move the email to Trash: %s", e.Type)
	}
	return nil
}

// Reactions stay on the Matrix side (ruling 20): accepted, nothing sent.
// The one exception is 📤 or ❌ on a message of a waiting email (ruling 5a),
// which sends or cancels that email and is then redacted by the bot, like
// the bot's own ⏳, 📤 and ❌. bridgev2 drops events from the bridge
// bot and ghosts before they reach here, so the bot's own 📤 and ❌ do not
// count.
func (c *EmailClient) PreHandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (bridgev2.MatrixReactionPreResponse, error) {
	return bridgev2.MatrixReactionPreResponse{SenderID: c.GetUserID(), Emoji: msg.Content.RelatesTo.Key}, nil
}

func (c *EmailClient) HandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (*database.Reaction, error) {
	target := msg.Content.RelatesTo.EventID
	key := strings.TrimSuffix(msg.Content.RelatesTo.Key, "\ufe0f")
	if key != sendNowReaction && key != cancelReaction {
		return &database.Reaction{}, nil
	}
	room, ok := c.pending.waitingIn(target)
	if !ok {
		return &database.Reaction{}, nil
	}
	reason := "Sent the email now"
	if key == sendNowReaction {
		c.pending.sendNow(ctx, room)
	} else {
		c.pending.cancel(ctx, room)
		reason = "Cancelled the email"
	}
	// The control is spent, so it goes with the bot's three. bridgev2
	// ignores the bot's own redaction, so nothing is stored for it either.
	c.out.redact(ctx, msg.Portal.MXID, msg.Event.ID, reason)
	return nil, errControlUsed
}

func (c *EmailClient) HandleMatrixReactionRemove(ctx context.Context, msg *bridgev2.MatrixReactionRemove) error {
	return nil
}
