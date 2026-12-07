package connector

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

type fakeUploader struct{ uploads []string }

func (f *fakeUploader) UploadMedia(ctx context.Context, roomID id.RoomID, data []byte, fileName, mimeType string) (id.ContentURIString, *event.EncryptedFileInfo, error) {
	f.uploads = append(f.uploads, fileName)
	return id.ContentURIString(fmt.Sprintf("mxc://example.org/%d", len(f.uploads))), nil, nil
}

func htmlEmail(id, body string) *jmap.Email {
	e := mkEmail(id, "T-"+id, "bob@example.net", []string{"me@example.org"}, nil)
	e.Subject = "Plans for Thursday"
	e.HTMLBody = []jmap.BodyPart{{PartID: "1", Type: "text/html"}}
	e.BodyValues = map[string]jmap.BodyValue{"1": {Value: body}}
	return e
}

func partByID(cm *bridgev2.ConvertedMessage, partID string) *bridgev2.ConvertedMessagePart {
	for _, p := range cm.Parts {
		if string(p.ID) == partID {
			return p
		}
	}
	return nil
}

func TestConvertCleansBodyAndAttachesOriginal(t *testing.T) {
	c, _ := newTestClient(t)
	up := &fakeUploader{}
	orig := `<div>See you <b>then</b>.</div><blockquote type="cite">old stuff</blockquote>`
	cm, err := c.convertEmail(context.Background(), up, "!room:example.org", htmlEmail("M1", orig), convertOpts{firstInThread: true})
	if err != nil {
		t.Fatal(err)
	}
	text := partByID(cm, "")
	if text == nil || text.Content.MsgType != event.MsgText || text.Content.Format != event.FormatHTML {
		t.Fatalf("text part %+v", text)
	}
	if !strings.Contains(text.Content.FormattedBody, "<strong>then</strong>") || strings.Contains(text.Content.FormattedBody, "old stuff") {
		t.Errorf("body %q", text.Content.FormattedBody)
	}
	original := partByID(cm, "original")
	if original == nil || original.Content.MsgType != event.MsgFile || !strings.HasSuffix(original.Content.FileName, ".html") || original.Content.Info.MimeType != "text/html" {
		t.Fatalf("original part %+v", original)
	}
	if meta := text.DBMetadata.(*MessageMetadata); meta.MessageID != "M1@example.com" || meta.Subject != "Plans for Thursday" || meta.From != "bob@example.net" {
		t.Errorf("metadata %+v", meta)
	}

	c.Main.Config.AttachOriginal = false
	cm, _ = c.convertEmail(context.Background(), up, "!room:example.org", htmlEmail("M1", orig), convertOpts{})
	if partByID(cm, "original") != nil {
		t.Error("attach_original off still attaches")
	}
}

// Ruling 8: the first message of a thread starts with the subject in bold
// and carries it in a namespaced key; replies do not repeat it.
func TestConvertSubjectLine(t *testing.T) {
	c, _ := newTestClient(t)
	cm, _ := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", htmlEmail("M1", "<p>hi</p>"), convertOpts{firstInThread: true})
	text := partByID(cm, "")
	if !strings.HasPrefix(text.Content.FormattedBody, "<strong>Plans for Thursday</strong><br>") || !strings.HasPrefix(text.Content.Body, "**Plans for Thursday**\n") {
		t.Errorf("subject line: %q / %q", text.Content.FormattedBody, text.Content.Body)
	}
	if text.Extra[subjectKey] != "Plans for Thursday" {
		t.Errorf("namespaced key %v", text.Extra)
	}
	cm, _ = c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", htmlEmail("M2", "<p>hi</p>"), convertOpts{})
	text = partByID(cm, "")
	if strings.Contains(text.Content.Body, "Plans") || text.Extra[subjectKey] != nil {
		t.Errorf("reply repeats subject: %q %v", text.Content.Body, text.Extra)
	}
}

// Ruling 10: real attachments become their own parts; small inline images
// do not.
func TestConvertAttachments(t *testing.T) {
	c, fm := newTestClient(t)
	fm.blobs["Bphoto"] = make([]byte, 200*1024)
	fm.blobs["Blogo"] = make([]byte, 2*1024)
	fm.blobs["Bpdf"] = []byte("%PDF-1.7")
	fm.blobs["Bpixel"] = make([]byte, 43)
	fm.blobs["Binline"] = make([]byte, 50*1024)
	e := htmlEmail("M1", `<p>Photos attached <img src="cid:logo1"> <img src="cid:big1"></p>`)
	e.Attachments = []jmap.BodyPart{
		{BlobID: "Bphoto", Type: "image/jpeg", Name: "beach.jpg", Size: 200 * 1024, Disposition: "attachment"},
		{BlobID: "Blogo", Type: "image/png", Name: "image001.png", Size: 2 * 1024, Disposition: "inline", Cid: "logo1"},
		{BlobID: "Bpdf", Type: "application/pdf", Name: "invoice.pdf", Size: 8, Disposition: "attachment"},
		{BlobID: "Bpixel", Type: "image/gif", Name: "", Size: 43, Disposition: "inline"},
		{BlobID: "Binline", Type: "image/png", Name: "pasted.png", Size: 50 * 1024, Disposition: "inline", Cid: "big1"},
	}
	up := &fakeUploader{}
	cm, err := c.convertEmail(context.Background(), up, "!r:example.org", e, convertOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, p := range cm.Parts {
		if strings.HasPrefix(string(p.ID), "file:") {
			kinds = append(kinds, string(p.Content.MsgType)+"="+p.Content.Body)
		}
	}
	want := "m.image=beach.jpg m.file=invoice.pdf m.image=pasted.png"
	if strings.Join(kinds, " ") != want {
		t.Errorf("attachments %v, want %s", kinds, want)
	}
	textAt, fileAt := -1, -1
	for i, p := range cm.Parts {
		switch {
		case p.ID == "":
			textAt = i
		case fileAt < 0 && strings.HasPrefix(string(p.ID), "file:"):
			fileAt = i
		}
	}
	if textAt < 0 || fileAt < textAt {
		t.Error("the email text comes before its attachments")
	}
}

func TestConvertDropsQuotedInlineImages(t *testing.T) {
	// How Fastmail sends a reply: the quoted message's pictures ride along as
	// cid parts referenced only inside the quote. They are history, not new.
	c, fm := newTestClient(t)
	fm.blobs["Bmine"] = make([]byte, 50*1024)
	fm.blobs["Bquoted"] = make([]byte, 400*1024)
	e := htmlEmail("M1", `<p>Here is ours <img src="cid:mine1"></p>`+
		`<div>On Thu, Bob wrote:</div><blockquote type="cite"><p>Look <img src="cid:quoted1"></p></blockquote>`)
	e.Attachments = []jmap.BodyPart{
		{BlobID: "Bmine", Type: "image/png", Name: "mine.png", Size: 50 * 1024, Disposition: "inline", Cid: "<mine1>"},
		{BlobID: "Bquoted", Type: "image/png", Name: "quoted.png", Size: 400 * 1024, Disposition: "inline", Cid: "<quoted1>"},
	}
	cm, err := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", e, convertOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, p := range cm.Parts {
		if strings.HasPrefix(string(p.ID), "file:") {
			files = append(files, p.Content.Body)
		}
	}
	if strings.Join(files, " ") != "mine.png" {
		t.Errorf("attachments %v, want only mine.png", files)
	}
}

// The attached original goes first: a room's newest event is what chat
// lists preview, and that should be the email's text, not "Re.html".
func TestConvertOriginalBeforeText(t *testing.T) {
	c, fm := newTestClient(t)
	fm.blobs["Bpdf"] = []byte("%PDF-1.7")
	e := htmlEmail("M1", `<p>See attached</p>`)
	e.Attachments = []jmap.BodyPart{{BlobID: "Bpdf", Type: "application/pdf", Name: "invoice.pdf", Size: 8, Disposition: "attachment"}}
	cm, err := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", e, convertOpts{joined: []string{personKey("", "carol@example.net")}})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, p := range cm.Parts {
		order = append(order, string(p.ID))
	}
	if got := strings.Join(order, ","); got != "original,notice,,file:0" {
		t.Errorf("part order %q, want original,notice,,file:0", got)
	}
}

func TestConvertAttachmentTooLarge(t *testing.T) {
	c, fm := newTestClient(t)
	c.Main.maxFileSize = 1024
	fm.blobs["Bbig"] = make([]byte, 4096)
	e := htmlEmail("M1", "<p>big file</p>")
	e.Attachments = []jmap.BodyPart{{BlobID: "Bbig", Type: "video/mp4", Name: "clip.mp4", Size: 4096, Disposition: "attachment"}}
	cm, err := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", e, convertOpts{})
	if err != nil {
		t.Fatal(err)
	}
	note := partByID(cm, "file:0")
	if note == nil || note.Content.MsgType != event.MsgNotice || !strings.Contains(note.Content.Body, "clip.mp4") || !strings.Contains(note.Content.Body, "https://app.fastmail.com/") {
		t.Errorf("too-large note %+v", note)
	}
}

// Ruling 22: out-of-office replies are notices, which the default push
// rules do not notify for.
func TestConvertAutoReplyIsNotice(t *testing.T) {
	c, _ := newTestClient(t)
	e := htmlEmail("M1", "<p>I am away until Monday.</p>")
	e.AutoSubmitted = "auto-replied"
	if kind := classifyEmail(e); kind != mailAutoReply {
		t.Fatalf("kind %v", kind)
	}
	cm, _ := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", e, convertOpts{})
	if partByID(cm, "").Content.MsgType != event.MsgNotice {
		t.Error("auto-reply not a notice")
	}
}

func TestClassify(t *testing.T) {
	e := mkEmail("M1", "T1", "MAILER-DAEMON@example.net", []string{"me@example.org"}, nil)
	if classifyEmail(e) != mailBounce {
		t.Error("mailer-daemon")
	}
	e = mkEmail("M1", "T1", "postmaster@example.net", []string{"me@example.org"}, nil)
	e.ContentType = `multipart/report; report-type=delivery-status; boundary="x"`
	if classifyEmail(e) != mailBounce {
		t.Error("delivery-status report")
	}
	e = mkEmail("M1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	e.AutoSubmitted = "auto-generated"
	if classifyEmail(e) != mailNormal {
		t.Error("auto-generated is not an out-of-office reply")
	}
	e.AutoSubmitted = "auto-replied; owner-email=bob@example.net"
	if classifyEmail(e) != mailAutoReply {
		t.Error("auto-replied with parameters")
	}
}

func TestBounceOriginalMessageID(t *testing.T) {
	raw := "Received: from x\r\nMessage-ID: <abc123@example.org>\r\nSubject: Hi\r\n\r\nbody"
	if got := originalMessageID([]byte(raw)); got != "abc123@example.org" {
		t.Errorf("got %q", got)
	}
	if got := originalMessageID([]byte("garbage")); got != "" {
		t.Errorf("garbage gave %q", got)
	}
}

// textEmail is an email as Fastmail returns one with both bodies: a text
// part and an HTML part.
func textEmail(id, text, htm string) *jmap.Email {
	e := mkEmail(id, "T-"+id, "bob@example.net", []string{"me@example.org"}, nil)
	e.Subject = ""
	e.TextBody = []jmap.BodyPart{{PartID: "1", Type: "text/plain"}}
	e.HTMLBody = []jmap.BodyPart{{PartID: "2", Type: "text/html"}}
	e.BodyValues = map[string]jmap.BodyValue{"1": {Value: text}, "2": {Value: htm}}
	return e
}

// An email that is only an attachment bridges as that attachment: no empty
// text event (which clients show as an unknown message) and no original
// file for an HTML body with nothing visible in it. The attachment carries
// the email's state in the text part's place.
func TestConvertEmptyBodyWithAttachment(t *testing.T) {
	for _, htm := range []string{
		"",
		" \r\n",
		"<div><br></div>",
		"<div></div>", // what fillBody writes for a file sent alone from Matrix
		`<html><head><style>p{margin:0}</style></head><body><p>&nbsp;</p><div class="signature"></div></body></html>`,
	} {
		c, fm := newTestClient(t)
		fm.blobs["Bjson"] = []byte(`{"a":1}`)
		e := textEmail("M1", "", htm)
		e.Attachments = []jmap.BodyPart{{BlobID: "Bjson", Type: "application/json", Name: "harris-kb.json", Size: 7, Disposition: "attachment"}}
		up := &fakeUploader{}
		cm, err := c.convertEmail(context.Background(), up, "!r:example.org", e, convertOpts{})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, p := range cm.Parts {
			parts = append(parts, fmt.Sprintf("%q=%s:%q", p.ID, p.Content.MsgType, p.Content.Body))
		}
		if got := strings.Join(parts, " "); got != `""=m.file:"harris-kb.json"` {
			t.Errorf("html %q: parts %s", htm, got)
		}
		if strings.Join(up.uploads, ",") != "harris-kb.json" {
			t.Errorf("html %q: uploads %v", htm, up.uploads)
		}
		if p := partByID(cm, ""); p == nil || p.DBMetadata == nil || p.DBMetadata.(*MessageMetadata).MessageID != "M1@example.com" {
			t.Errorf("html %q: the attachment does not carry the email's state", htm)
		}
	}
}

// An email with no body and no attachments still shows something: its
// subject, or a placeholder when it has none. Never an empty event.
func TestConvertEmptyEmail(t *testing.T) {
	c, _ := newTestClient(t)
	for _, tc := range []struct{ subject, want string }{
		{"Lunch?", "Lunch?"},
		{"", "(empty email)"},
	} {
		e := textEmail("M1", "", "<div><br></div>")
		e.Subject = tc.subject
		up := &fakeUploader{}
		cm, err := c.convertEmail(context.Background(), up, "!r:example.org", e, convertOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if len(cm.Parts) != 1 || len(up.uploads) != 0 {
			t.Fatalf("subject %q: %d parts, uploads %v", tc.subject, len(cm.Parts), up.uploads)
		}
		text := partByID(cm, "")
		if text == nil || !strings.Contains(text.Content.Body, tc.want) || !strings.Contains(text.Content.FormattedBody, tc.want) {
			t.Errorf("subject %q: text part %+v", tc.subject, text)
		}
	}
}

// Every event made for one email carries its JMAP email id, so a client can
// pair the original with its text: here the original, the text and two
// attachments, then an email that is only an attachment and a newly CC'd
// notice.
func TestConvertTagsEveryPartWithEmailID(t *testing.T) {
	c, fm := newTestClient(t)
	fm.blobs["Bphoto"] = make([]byte, 200*1024)
	fm.blobs["Bpdf"] = []byte("%PDF-1.7")
	e := htmlEmail("M1", `<p>Two files attached</p>`)
	e.Attachments = []jmap.BodyPart{
		{BlobID: "Bphoto", Type: "image/jpeg", Name: "beach.jpg", Size: 200 * 1024, Disposition: "attachment"},
		{BlobID: "Bpdf", Type: "application/pdf", Name: "invoice.pdf", Size: 8, Disposition: "attachment"},
	}
	cm, err := c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", e, convertOpts{firstInThread: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.Parts) != 4 {
		t.Fatalf("%d parts, want the original, the text and two attachments", len(cm.Parts))
	}
	for _, p := range cm.Parts {
		if got := p.Extra[emailIDKey]; got != "M1" {
			t.Errorf("part %q has %s %v, want M1", p.ID, emailIDKey, got)
		}
	}
	if partByID(cm, "original").Extra["net.graysons.email.original"] != true || partByID(cm, "").Extra[subjectKey] != "Plans for Thursday" {
		t.Error("the original and subject keys are gone")
	}

	only := htmlEmail("M2", "")
	only.Subject = ""
	only.Attachments = e.Attachments[1:]
	cm, err = c.convertEmail(context.Background(), &fakeUploader{}, "!r:example.org", only, convertOpts{joined: []string{personKey("", "carol@example.net")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.Parts) != 2 {
		t.Fatalf("%d parts, want the notice and the attachment", len(cm.Parts))
	}
	for _, p := range cm.Parts {
		if got := p.Extra[emailIDKey]; got != "M2" {
			t.Errorf("part %q has %s %v, want M2", p.ID, emailIDKey, got)
		}
	}
}
