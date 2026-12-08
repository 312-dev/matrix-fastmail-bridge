package connector

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// quotedEmail is an email from Bob with a plain and an HTML body, sent at
// 3:04 PM in his own time zone (UTC-6).
func quotedEmail() *jmap.Email {
	e := mkEmail("E1", "T1", "bob@example.net", []string{"me@example.org"}, nil)
	e.From[0].Name = "Bob Smith"
	e.Subject = "Friday"
	sent := time.Date(2026, 12, 4, 15, 4, 0, 0, time.FixedZone("", -6*3600))
	e.SentAt = &sent
	e.TextBody = []jmap.BodyPart{{PartID: "1", Type: "text/plain"}}
	e.HTMLBody = []jmap.BodyPart{{PartID: "2", Type: "text/html"}}
	e.BodyValues = map[string]jmap.BodyValue{
		"1": {Value: "Are you free Friday?\n\nBob"},
		"2": {Value: "<html><head><style>p{color:red}</style></head><body><p>Are you free <b>Friday</b>?</p><p>Bob</p></body></html>"},
	}
	return e
}

func quoteFixture(t *testing.T) (*EmailClient, *fakeMail, func(text string) *jmap.Draft) {
	t.Helper()
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	c.Main.Config.QuoteReplies = true
	e := quotedEmail()
	fm.addEmail(e)
	saveIncoming(t, c, portal, e)
	send := func(text string) *jmap.Draft {
		t.Helper()
		n := len(fm.sent)
		if _, err := c.HandleMatrixMessage(context.Background(), matrixMsg(portal, text)); err != nil {
			t.Fatal(err)
		}
		if len(fm.sent) != n+1 {
			t.Fatalf("sent %d, want %d", len(fm.sent), n+1)
		}
		return fm.sent[n]
	}
	return c, fm, send
}

const wantAttribution = "On Fri, Dec 4, 2026 at 3:04 PM, Bob Smith <bob@example.net> wrote:"

// Ruling 5b: a reply carries the email it answers below the user's text,
// with an attribution line, as "> " lines and as an HTML blockquote.
func TestReplyQuotesTheEmail(t *testing.T) {
	_, _, send := quoteFixture(t)
	d := send("yes!")
	if !strings.HasPrefix(d.TextBody, "yes!\n\n"+wantAttribution+"\n> Are you free") {
		t.Errorf("text body %q", d.TextBody)
	}
	for _, l := range strings.Split(d.TextBody, "\n")[3:] {
		if !strings.HasPrefix(l, ">") {
			t.Errorf("unquoted line %q in %q", l, d.TextBody)
		}
	}
	if !strings.HasPrefix(d.HTMLBody, "<div>yes!</div><br><div>On Fri, Dec 4, 2026 at 3:04 PM, Bob Smith &lt;bob@example.net&gt; wrote:<br></div><blockquote type=\"cite\"") ||
		!strings.Contains(d.HTMLBody, "<strong>Friday</strong>") || !strings.HasSuffix(d.HTMLBody, "</blockquote>") {
		t.Errorf("html body %q", d.HTMLBody)
	}
	if strings.Contains(d.HTMLBody, "<style") || strings.Contains(d.HTMLBody, "color:red") {
		t.Errorf("the original's style survived: %q", d.HTMLBody)
	}
}

// An account that turned quoting off sends just its text, whatever the
// bridge's setting; the command reports and changes the choice.
func TestQuoteRepliesOffForAccount(t *testing.T) {
	c, _, send := quoteFixture(t)
	if got := c.cmdQuoteReplies(context.Background(), "off"); !strings.Contains(got, "without quoting") {
		t.Errorf("command said %q", got)
	}
	if d := send("yes!"); d.TextBody != "yes!" || d.HTMLBody != "<div>yes!</div>" {
		t.Errorf("quoted while off: %q / %q", d.TextBody, d.HTMLBody)
	}
	if got := c.cmdQuoteReplies(context.Background(), ""); !strings.Contains(got, "without quoting") {
		t.Errorf("command shows %q", got)
	}
	_ = c.cmdQuoteReplies(context.Background(), "on")
	c.Main.Config.QuoteReplies = false
	if d := send("again"); !strings.Contains(d.TextBody, wantAttribution) {
		t.Errorf("account turned it on but the reply has no quote: %q", d.TextBody)
	}
	if got := c.cmdQuoteReplies(context.Background(), "maybe"); !strings.HasPrefix(got, "Usage") {
		t.Errorf("bad argument answered %q", got)
	}
}

// A message that starts a new thread answers nothing, so it quotes nothing.
func TestNewThreadHasNoQuote(t *testing.T) {
	c, fm, _, portal := outgoingFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	c.Main.Config.QuoteReplies = true
	e := quotedEmail()
	fm.addEmail(e)
	saveIncoming(t, c, portal, e)
	m := matrixMsg(portal, "new topic")
	m.Event.Content.Raw[subjectKey] = "Garden party"
	if _, err := c.HandleMatrixMessage(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if d := fm.sent[0]; d.TextBody != "new topic" {
		t.Errorf("new thread quoted: %q", d.TextBody)
	}
}

// When Fastmail cannot return the email being answered, the reply still
// goes, without a quote.
func TestReplySentWhenQuoteMissing(t *testing.T) {
	c, fm, send := quoteFixture(t)
	_ = c
	delete(fm.emails, "E1")
	d := send("yes!")
	if d.TextBody != "yes!" || len(d.InReplyTo) == 0 {
		t.Errorf("draft %+v", d)
	}
}

// GET /v3/settings shows the account's choice; PUT changes it.
func TestSettingsEndpoint(t *testing.T) {
	c, _, send := quoteFixture(t)
	call := func(method, body string) (int, string) {
		w := httptest.NewRecorder()
		c.serveSettings(w, httptest.NewRequest(method, "/v3/settings", strings.NewReader(body)))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, body := call(http.MethodGet, ""); code != 200 || body != `{"quote_replies":true}` {
		t.Errorf("GET %d %s", code, body)
	}
	if code, body := call(http.MethodPut, `{"quote_replies":false}`); code != 200 || body != `{"quote_replies":false}` {
		t.Errorf("PUT %d %s", code, body)
	}
	if d := send("yes!"); d.TextBody != "yes!" {
		t.Errorf("quoted after PUT false: %q", d.TextBody)
	}
	if code, _ := call(http.MethodPut, `{"other":1}`); code != http.StatusBadRequest {
		t.Errorf("PUT without quote_replies answered %d", code)
	}
}
