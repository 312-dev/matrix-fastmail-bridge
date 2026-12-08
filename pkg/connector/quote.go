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

// Reply quoting (ruling 5b): an email the bridge sends as a reply carries
// the email it answers below the user's text, the way an email client's
// Reply does. On by default (quote_replies); each account can turn it off
// with the quote-replies command or GET/PUT /v3/settings, which Seam's
// account settings use.

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
	"github.com/312-dev/matrix-fastmail-bridge/pkg/mailbody"
)

// quoteReplies reports whether this account's replies quote the email they
// answer: its own choice if it made one, else the bridge's setting.
func (c *EmailClient) quoteReplies() bool {
	if m, ok := c.UserLogin.Metadata.(*UserLoginMetadata); ok && m.QuoteReplies != nil {
		return *m.QuoteReplies
	}
	return c.Main.Config.QuoteReplies
}

func (c *EmailClient) setQuoteReplies(ctx context.Context, on bool) error {
	m, ok := c.UserLogin.Metadata.(*UserLoginMetadata)
	if !ok {
		return nil
	}
	m.QuoteReplies = &on
	if c.UserLogin.Bridge == nil {
		return nil
	}
	return c.UserLogin.Save(ctx)
}

var quoteProperties = []string{"id", "from", "sentAt", "receivedAt", "textBody", "htmlBody", "bodyValues"}

// appendQuote adds the email emailID below the draft's text, as plain text
// with "> " lines and as HTML in a blockquote. The quote is the whole
// original, its own quoted history included, cleaned to the same HTML the
// bridge posts to Matrix (no scripts, styles or remote pictures). If the
// email cannot be fetched the reply goes without a quote rather than not at
// all.
func (c *EmailClient) appendQuote(ctx context.Context, d *jmap.Draft, emailID string) {
	if emailID == "" {
		return
	}
	list, _, _, err := c.API.GetEmails(ctx, []string{emailID}, quoteProperties, true)
	if err != nil || len(list) == 0 {
		zerolog.Ctx(ctx).Warn().Err(err).Str("email_id", emailID).Msg("Sending the reply without a quote: the email it answers could not be fetched")
		return
	}
	e := &list[0]
	htmlSrc, textSrc := bodyText(e, e.HTMLBody), bodyText(e, e.TextBody)
	var body mailbody.Body
	if strings.TrimSpace(htmlSrc) != "" && !(len(e.HTMLBody) == 1 && e.HTMLBody[0].Type == "text/plain") {
		body = mailbody.FromHTML(htmlSrc, mailbody.Options{})
	} else {
		body = mailbody.FromText(textSrc, mailbody.Options{})
	}
	if strings.TrimSpace(body.Text) == "" {
		return
	}
	attribution := quoteAttribution(e)
	lines := strings.Split(strings.TrimRight(body.Text, "\n"), "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	d.TextBody += "\n\n" + attribution + "\n" + strings.Join(lines, "\n")
	d.HTMLBody += "<br><div>" + html.EscapeString(attribution) + "<br></div>" +
		`<blockquote type="cite" style="margin:0 0 0 .8ex;border-left:1px solid #ccc;padding-left:1ex">` +
		body.HTML + "</blockquote>"
}

// quoteAttribution is the line above a quote: "On Mon, Dec 7, 2026 at
// 3:04 PM, Alice <alice@example.com> wrote:", in the sender's own time zone
// when the email has a Date header.
func quoteAttribution(e *jmap.Email) string {
	when := e.ReceivedAt
	if e.SentAt != nil {
		when = *e.SentAt
	}
	who := "someone"
	if len(e.From) > 0 {
		f := e.From[0]
		switch {
		case f.Name != "" && f.Email != "":
			who = f.Name + " <" + f.Email + ">"
		case f.Email != "":
			who = f.Email
		case f.Name != "":
			who = f.Name
		}
	}
	return "On " + when.Format("Mon, Jan 2, 2006 at 3:04 PM") + ", " + who + " wrote:"
}

// cmdQuoteReplies answers the quote-replies command: on or off sets this
// account's choice, nothing shows it.
func (c *EmailClient) cmdQuoteReplies(ctx context.Context, arg string) string {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "":
	case "on", "yes", "true":
		if err := c.setQuoteReplies(ctx, true); err != nil {
			return "Not saved: " + err.Error()
		}
	case "off", "no", "false":
		if err := c.setQuoteReplies(ctx, false); err != nil {
			return "Not saved: " + err.Error()
		}
	default:
		return "Usage: quote-replies [on|off]"
	}
	if c.quoteReplies() {
		return "Replies quote the email they answer."
	}
	return "Replies are sent without quoting the email they answer."
}

// settingsView is the body of GET and PUT /v3/settings.
type settingsView struct {
	QuoteReplies *bool `json:"quote_replies"`
}

var errSettingsNoLogin = mautrix.RespError{ErrCode: mautrix.MNotFound.ErrCode, Err: "No Fastmail login.", StatusCode: http.StatusNotFound}

var errSettingsBadJSON = mautrix.RespError{ErrCode: mautrix.MBadJSON.ErrCode, Err: `Expected {"quote_replies": true|false}.`, StatusCode: http.StatusBadRequest}

// serveSettings answers GET /v3/settings with this account's settings and
// PUT /v3/settings by changing the ones the body names.
func (c *EmailClient) serveSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		var in settingsView
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.QuoteReplies == nil {
			errSettingsBadJSON.Write(w)
			return
		}
		if err := c.setQuoteReplies(r.Context(), *in.QuoteReplies); err != nil {
			mautrix.MUnknown.WithMessage(err.Error()).Write(w)
			return
		}
	}
	on := c.quoteReplies()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(settingsView{QuoteReplies: &on})
}

// loginClient is the user's Fastmail login, for the account-wide routes.
func loginClient(user *bridgev2.User) *EmailClient {
	if user == nil {
		return nil
	}
	for _, l := range user.GetUserLogins() {
		if c, ok := l.Client.(*EmailClient); ok {
			return c
		}
	}
	return nil
}
