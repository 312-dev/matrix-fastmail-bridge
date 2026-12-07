package connector

// Email to Matrix message (rulings 7, 8, 10, 22). One email is one message
// of several parts: the full original as an .html file first (so the room's
// newest event, which chat lists preview, is never it), then any notice of
// newly CC'd people, the cleaned text, and each real attachment below it.
// An original with nothing visible in it is left out, and an email with no
// text but attachments is its attachments alone.

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net/mail"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
	"github.com/312-dev/matrix-fastmail-bridge/pkg/mailbody"
)

// subjectKey carries an email's exact subject in message content: on the
// first message of each thread for incoming mail, and on an outgoing message
// to start a new thread with that subject (ruling 8).
const subjectKey = "net.graysons.email.subject"

// emailIDKey carries the JMAP id of the email an event was made from, on
// every event of that email (the original, the text, each attachment, a
// newly CC'd notice), so a client can tell which events belong together.
const emailIDKey = "net.graysons.email.id"

type mailKind int

const (
	mailNormal mailKind = iota
	mailAutoReply
	mailBounce
)

var bounceSenderRe = regexp.MustCompile(`(?i)^(mailer-daemon|postmaster|mail-daemon)@`)

// classifyEmail sorts automatic mail (ruling 22). Mailing list posts are
// handled by routing, not here.
func classifyEmail(e *jmap.Email) mailKind {
	ct := strings.ToLower(e.ContentType)
	if strings.Contains(ct, "multipart/report") && strings.Contains(ct, "delivery-status") {
		return mailBounce
	}
	if bounceSenderRe.MatchString(firstAddress(e.From)) {
		return mailBounce
	}
	if v := strings.ToLower(strings.TrimSpace(e.AutoSubmitted)); strings.HasPrefix(v, "auto-replied") {
		return mailAutoReply
	}
	return mailNormal
}

// originalMessageID reads the Message-ID from the returned headers in a
// bounce (a message/rfc822 or text/rfc822-headers part).
func originalMessageID(raw []byte) string {
	if !bytes.Contains(raw, []byte("\n\n")) && !bytes.Contains(raw, []byte("\r\n\r\n")) {
		raw = append(raw, "\r\n\r\n"...)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(msg.Header.Get("Message-Id")), "<>")
}

type mediaUploader interface {
	UploadMedia(ctx context.Context, roomID id.RoomID, data []byte, fileName, mimeType string) (id.ContentURIString, *event.EncryptedFileInfo, error)
}

type convertOpts struct {
	// firstInThread puts the subject on the message (ruling 8).
	firstInThread bool
	// joined are people newly CC'd into a group room, announced in a notice.
	joined []string
}

func addressList(list []jmap.EmailAddress) []string {
	var out []string
	for _, a := range list {
		if n := normalizeAddress(a.Email); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func emailMetadata(e *jmap.Email, fromMe bool, trashID string) *MessageMetadata {
	meta := &MessageMetadata{
		ThreadID:   e.ThreadID,
		References: e.References,
		Subject:    e.Subject,
		From:       firstAddress(e.From),
		To:         addressList(e.To),
		CC:         addressList(e.CC),
		FromMe:     fromMe,
		Seen:       e.Keywords["$seen"],
		Flagged:    e.Keywords["$flagged"],
		Trashed:    trashID != "" && e.MailboxIDs[trashID],
	}
	if len(e.MessageID) > 0 {
		meta.MessageID = e.MessageID[0]
	}
	return meta
}

func bodyText(e *jmap.Email, parts []jmap.BodyPart) string {
	var b strings.Builder
	for _, p := range parts {
		if v, ok := e.BodyValues[p.PartID]; ok {
			b.WriteString(v.Value)
		}
	}
	return b.String()
}

// fastmailLink opens an email in Fastmail's web app.
func fastmailLink(e *jmap.Email) string {
	return "https://app.fastmail.com/mail/Inbox/" + url.PathEscape(e.ThreadID) + "." + url.PathEscape(e.ID)
}

func (c *EmailClient) convertEmail(ctx context.Context, up mediaUploader, roomID id.RoomID, e *jmap.Email, opts convertOpts) (*bridgev2.ConvertedMessage, error) {
	cleanOpts := mailbody.Options{StripQuotes: c.Main.Config.StripQuotes, StripSignatures: c.Main.Config.StripSignatures}
	htmlSrc := bodyText(e, e.HTMLBody)
	textSrc := bodyText(e, e.TextBody)
	var body mailbody.Body
	if strings.TrimSpace(htmlSrc) != "" && !(len(e.HTMLBody) == 1 && e.HTMLBody[0].Type == "text/plain") {
		body = mailbody.FromHTML(htmlSrc, cleanOpts)
	} else {
		body = mailbody.FromText(textSrc, cleanOpts)
	}

	content := &event.MessageEventContent{
		MsgType:       event.MsgText,
		Body:          body.Text,
		Format:        event.FormatHTML,
		FormattedBody: body.HTML,
	}
	if classifyEmail(e) == mailAutoReply {
		content.MsgType = event.MsgNotice
	}
	extra := map[string]any{}
	if opts.firstInThread && strings.TrimSpace(e.Subject) != "" {
		content.Body = "**" + e.Subject + "**\n" + content.Body
		content.FormattedBody = "<strong>" + html.EscapeString(e.Subject) + "</strong><br>" + content.FormattedBody
		extra[subjectKey] = e.Subject
	}
	if strings.TrimSpace(content.Body) == "" {
		content.Body = e.Preview
		content.FormattedBody = html.EscapeString(e.Preview)
	}
	// Nothing to say: an email that is only attachments shows them alone,
	// below; one with none shows its subject, or a placeholder.
	emptyText := strings.TrimSpace(content.Body) == ""
	if emptyText {
		if s := strings.TrimSpace(e.Subject); s != "" {
			content.Body = "**" + s + "**"
			content.FormattedBody = "<strong>" + html.EscapeString(s) + "</strong>"
		} else {
			content.Body = "(empty email)"
			content.FormattedBody = "<em>(empty email)</em>"
		}
	}
	fromMe := c.isMine(firstAddress(e.From))
	cm := &bridgev2.ConvertedMessage{}
	if len(opts.joined) > 0 {
		var names []string
		for _, key := range opts.joined {
			p := c.personFromKey(key)
			label := p.primary()
			if p.Name != "" {
				label = p.Name + " (" + p.primary() + ")"
			}
			names = append(names, label)
		}
		cm.Parts = append(cm.Parts, &bridgev2.ConvertedMessagePart{
			ID:      partNotice,
			Type:    event.EventMessage,
			Content: &event.MessageEventContent{MsgType: event.MsgNotice, Body: "Added to the conversation: " + strings.Join(names, ", ")},
		})
	}
	textPart := &bridgev2.ConvertedMessagePart{
		ID:         partText,
		Type:       event.EventMessage,
		Content:    content,
		Extra:      extra,
		DBMetadata: emailMetadata(e, fromMe, c.mailbox("trash")),
	}
	cm.Parts = append(cm.Parts, textPart)
	textAt := len(cm.Parts) - 1

	cids := mailbody.ReferencedCIDs(htmlSrc)
	quoted := map[string]bool{}
	if body.CIDs != nil {
		for cid := range cids {
			if !body.CIDs[cid] {
				quoted[cid] = true
			}
		}
	}
	minInline := int64(c.Main.Config.MinInlineImageKB) * 1024
	maxSize := c.Main.maxAttachmentSize()
	for i, att := range e.Attachments {
		if quoted[strings.Trim(att.Cid, "<>")] || !keepAttachment(att, cids, minInline) {
			continue
		}
		part, err := c.convertAttachment(ctx, up, roomID, e, att, i, maxSize)
		if err != nil {
			return nil, err
		}
		cm.Parts = append(cm.Parts, part)
	}
	if emptyText && len(cm.Parts) > textAt+1 {
		// The first attachment takes the text part's place and the email's
		// state, as the first message of mail sent from Matrix does.
		first := cm.Parts[textAt+1]
		first.ID, first.Extra, first.DBMetadata = partText, extra, textPart.DBMetadata
		cm.Parts = slices.Delete(cm.Parts, textAt, textAt+1)
	}

	original := ""
	if mailbody.HasContent(htmlSrc) {
		original = htmlSrc
	} else if strings.TrimSpace(textSrc) != "" {
		original = "<pre>" + html.EscapeString(textSrc) + "</pre>"
	}
	// An original with nothing visible in it is not attached.
	if c.Main.Config.AttachOriginal && original != "" {
		name := originalFileName(e.Subject)
		data := []byte(original)
		url, file, err := up.UploadMedia(ctx, roomID, data, name, "text/html")
		if err != nil {
			return nil, fmt.Errorf("failed to upload the original email: %w", err)
		}
		// First, so the room's newest event (what chat lists preview) is the
		// text or an attachment, not the original.
		cm.Parts = slices.Insert(cm.Parts, 0, &bridgev2.ConvertedMessagePart{
			ID:   partOriginal,
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType:  event.MsgFile,
				Body:     name,
				FileName: name,
				URL:      url,
				File:     file,
				Info:     &event.FileInfo{MimeType: "text/html", Size: len(data)},
			},
			Extra: map[string]any{"net.graysons.email.original": true},
		})
	}
	for _, p := range cm.Parts {
		if p.Extra == nil {
			p.Extra = map[string]any{}
		}
		p.Extra[emailIDKey] = e.ID
	}
	return cm, nil
}

var unsafeNameRe = regexp.MustCompile(`[^\p{L}\p{N} ._-]+`)

func originalFileName(subject string) string {
	name := strings.TrimSpace(unsafeNameRe.ReplaceAllString(subject, ""))
	if len(name) > 60 {
		name = strings.TrimSpace(name[:60])
	}
	if name == "" {
		name = "email"
	}
	return name + ".html"
}

// keepAttachment drops what is not a real attachment (ruling 10): images
// shown inline in the body (by cid: or inline disposition) below
// min_inline_image_kb, which are logos, signature icons, spacers and
// tracking pixels. They remain in the attached original. convertEmail also
// drops parts shown only inside stripped quoted history: a Fastmail reply
// re-embeds the quoted message's pictures, which were bridged with it.
func keepAttachment(att jmap.BodyPart, cids map[string]bool, minInline int64) bool {
	if !strings.HasPrefix(strings.ToLower(att.Type), "image/") {
		return true
	}
	inline := strings.EqualFold(att.Disposition, "inline") || (att.Cid != "" && cids[strings.Trim(att.Cid, "<>")])
	return !inline || att.Size >= minInline
}

func msgTypeFor(mime string) event.MessageType {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return event.MsgImage
	case strings.HasPrefix(mime, "video/"):
		return event.MsgVideo
	case strings.HasPrefix(mime, "audio/"):
		return event.MsgAudio
	}
	return event.MsgFile
}

func (c *EmailClient) convertAttachment(ctx context.Context, up mediaUploader, roomID id.RoomID, e *jmap.Email, att jmap.BodyPart, i int, maxSize int64) (*bridgev2.ConvertedMessagePart, error) {
	name := att.Name
	if name == "" {
		name = "attachment" + extensionFor(att.Type)
	}
	partID := attachmentPartID(i)
	if maxSize > 0 && att.Size > maxSize {
		return &bridgev2.ConvertedMessagePart{
			ID:   partID,
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgNotice,
				Body: fmt.Sprintf("%s (%s) is too large to show here; open the email in Fastmail: %s",
					name, humanSize(att.Size), fastmailLink(e)),
			},
		}, nil
	}
	data, err := c.API.Download(ctx, att.BlobID, att.Type, name)
	if err != nil {
		return nil, fmt.Errorf("failed to download attachment %s: %w", name, err)
	}
	url, file, err := up.UploadMedia(ctx, roomID, data, name, att.Type)
	if err != nil {
		return nil, fmt.Errorf("failed to upload attachment %s: %w", name, err)
	}
	return &bridgev2.ConvertedMessagePart{
		ID:   partID,
		Type: event.EventMessage,
		Content: &event.MessageEventContent{
			MsgType:  msgTypeFor(att.Type),
			Body:     name,
			FileName: name,
			URL:      url,
			File:     file,
			Info:     &event.FileInfo{MimeType: att.Type, Size: len(data)},
		},
	}, nil
}

func extensionFor(mime string) string {
	_, sub, ok := strings.Cut(mime, "/")
	if !ok || strings.ContainsAny(sub, " ;+") {
		return ""
	}
	return "." + path.Base(sub)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
