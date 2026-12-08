package connector

// Bridge commands for what Matrix has no event for (rulings 5a, 6, 8, 19).
// Seam offers the same actions as buttons; any client can type these.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

var helpSectionEmail = commands.HelpSection{Name: "Email", Order: 25}

func (ec *EmailConnector) registerCommands() {
	proc, ok := ec.Bridge.Commands.(*commands.Processor)
	if !ok {
		return
	}
	portalCmd := func(name, args, desc string, fn func(ce *commands.Event, c *EmailClient)) *commands.FullHandler {
		return &commands.FullHandler{
			Name:           name,
			RequiresPortal: true,
			RequiresLogin:  true,
			Help:           commands.HelpMeta{Section: helpSectionEmail, Description: desc, Args: args},
			Func: func(ce *commands.Event) {
				login := ce.Bridge.GetCachedUserLoginByID(ce.Portal.Receiver)
				var c *EmailClient
				if login != nil {
					c, _ = login.Client.(*EmailClient)
				}
				if c == nil {
					ce.Reply("This room does not belong to a Fastmail login.")
					return
				}
				fn(ce, c)
			},
		}
	}
	proc.AddHandlers(
		&commands.FullHandler{
			Name:          "quote-replies",
			RequiresLogin: true,
			Help: commands.HelpMeta{Section: helpSectionEmail, Args: "[on|off]",
				Description: "Whether the emails you send quote the email they answer, as an email client's Reply does. Without an argument, shows the setting."},
			Func: func(ce *commands.Event) {
				if c := loginClient(ce.User); c != nil {
					ce.Reply("%s", c.cmdQuoteReplies(ce.Ctx, ce.RawArgs))
				}
			},
		},
		&commands.FullHandler{
			Name:          "clean-empty-rooms",
			RequiresLogin: true,
			Help: commands.HelpMeta{Section: helpSectionEmail, Args: "[--apply]",
				Description: "List your Fastmail rooms that hold nothing but state (no message at all). With --apply, delete them."},
			Func: func(ce *commands.Event) {
				apply := strings.TrimSpace(ce.RawArgs) == "--apply"
				for _, login := range ce.User.GetUserLogins() {
					if c, ok := login.Client.(*EmailClient); ok {
						ce.Reply("%s", c.cleanEmptyRooms(ce.Ctx, apply))
					}
				}
			},
		},
		&commands.FullHandler{
			Name:          "clean-alias-mail",
			RequiresLogin: true,
			Help: commands.HelpMeta{Section: helpSectionEmail, Args: "[--apply]",
				Description: "List mail an alias service (addy.io) forwarded into your note-to-self rooms. With --apply, redact it and remove the aliases' ghosts."},
			Func: func(ce *commands.Event) {
				apply := strings.TrimSpace(ce.RawArgs) == "--apply"
				for _, login := range ce.User.GetUserLogins() {
					if c, ok := login.Client.(*EmailClient); ok {
						ce.Reply("%s", c.cleanAliasMail(ce.Ctx, apply))
					}
				}
			},
		},
		portalCmd("send-now", "", "Send the waiting email now instead of at the end of its cooldown.",
			func(ce *commands.Event, c *EmailClient) { ce.Reply(c.cmdSendNow(ce.Ctx, ce.Portal)) }),
		portalCmd("cancel", "", "Drop the waiting email without sending it.",
			func(ce *commands.Event, c *EmailClient) {
				if reply := c.cmdCancel(ce.Ctx, ce.Portal); reply != "" {
					ce.Reply(reply)
				}
			}),
		portalCmd("subject", "[text]", "Start a new email thread with this subject on the next message. Without text, clears it.",
			func(ce *commands.Event, c *EmailClient) { ce.Reply(c.cmdSubject(ce.Ctx, ce.Portal, ce.RawArgs)) }),
		portalCmd("send-from", "[address]", "Choose which of your addresses this chat sends from. Without an address, lists them.",
			func(ce *commands.Event, c *EmailClient) { ce.Reply(c.cmdSendFrom(ce.Ctx, ce.Portal, ce.RawArgs)) }),
		portalCmd("forward", "<address or name>", "Reply to an email with this to forward it, with its attachments.",
			func(ce *commands.Event, c *EmailClient) {
				if ce.ReplyTo == "" {
					ce.Reply("Reply to the email you want to forward.")
					return
				}
				msg, err := ce.Bridge.DB.Message.GetPartByMXID(ce.Ctx, ce.ReplyTo)
				if err != nil || msg == nil || isPendingMessageID(msg.ID) {
					ce.Reply("That message is not an email.")
					return
				}
				if err = c.forwardEmail(ce.Ctx, ce.Portal, string(msg.ID), ce.RawArgs); err != nil {
					ce.Reply("Not forwarded: %s", err)
					return
				}
				ce.Reply("Forwarded.")
			}),
	)
}

func (c *EmailClient) cmdSendNow(ctx context.Context, portal *bridgev2.Portal) string {
	if !c.pending.sendNow(ctx, portal.PortalKey) {
		return "Nothing is waiting to be sent."
	}
	return "Sent."
}

// cmdCancel replies only when nothing was waiting: a cancel posts its own
// "Cancelled. Not sent." notice with the text.
func (c *EmailClient) cmdCancel(ctx context.Context, portal *bridgev2.Portal) string {
	if c.pending.cancel(ctx, portal.PortalKey) == 0 {
		return "Nothing is waiting to be sent."
	}
	return ""
}

func (c *EmailClient) savePortal(ctx context.Context, portal *bridgev2.Portal) {
	if portal.Bridge == nil {
		return
	}
	if err := portal.Save(ctx); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to save portal")
	}
}

func (c *EmailClient) cmdSubject(ctx context.Context, portal *bridgev2.Portal, text string) string {
	pm := portal.Metadata.(*PortalMetadata)
	pm.NextSubject = strings.TrimSpace(text)
	c.savePortal(ctx, portal)
	if pm.NextSubject == "" {
		return "Subject cleared; messages continue the latest thread."
	}
	return fmt.Sprintf("The next message starts a new thread: %s", pm.NextSubject)
}

func (c *EmailClient) cmdSendFrom(ctx context.Context, portal *bridgev2.Portal, address string) string {
	pm := portal.Metadata.(*PortalMetadata)
	address = normalizeAddress(address)
	if address == "" {
		_, current := c.sendingIdentity(pm)
		var lines []string
		for _, ident := range c.getIdentities() {
			mark := ""
			if ident.Email == current {
				mark = " (current)"
			}
			lines = append(lines, "- "+ident.Email+mark)
		}
		return "Addresses this chat can send from:\n" + strings.Join(lines, "\n")
	}
	if strings.Contains(address, "*") || identityFor(c.getIdentities(), address) == nil {
		return fmt.Sprintf("%s is not one of your Fastmail addresses.", address)
	}
	c.chooseSendFrom(ctx, portal, address, chosenByClient)
	return fmt.Sprintf("This chat now sends from %s.", address)
}

// forwardEmail sends a real "Fwd:" email (ruling 19). It goes out at once,
// outside the cooldown, and starts its own thread.
func (c *EmailClient) forwardEmail(ctx context.Context, portal *bridgev2.Portal, emailID, target string) error {
	p, err := c.resolvePerson(strings.TrimSpace(target))
	if err != nil {
		return err
	}
	to := p.primary()
	if to == "" {
		return errors.New("no address to forward to")
	}
	list, _, _, err := c.API.GetEmails(ctx, []string{emailID}, nil, true)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errors.New("the email is no longer in Fastmail")
	}
	e := &list[0]
	ident, from := c.sendingIdentity(portal.Metadata.(*PortalMetadata))
	d := &jmap.Draft{
		IdentityID: ident.ID,
		From:       jmap.EmailAddress{Name: ident.Name, Email: from},
		To:         []jmap.EmailAddress{{Email: to}},
		Subject:    "Fwd: " + strings.TrimSpace(e.Subject),
		MessageID:  newMessageID(from),
	}
	joinAddrs := func(l []jmap.EmailAddress) string {
		var out []string
		for _, a := range l {
			if a.Name != "" {
				out = append(out, a.Name+" <"+a.Email+">")
			} else {
				out = append(out, a.Email)
			}
		}
		return strings.Join(out, ", ")
	}
	header := []string{
		"---------- Forwarded message ----------",
		"From: " + joinAddrs(e.From),
		"Date: " + e.ReceivedAt.Format("Mon, 2 Jan 2006 at 15:04"),
		"Subject: " + e.Subject,
		"To: " + joinAddrs(e.To),
	}
	if len(e.CC) > 0 {
		header = append(header, "Cc: "+joinAddrs(e.CC))
	}
	text := bodyText(e, e.TextBody)
	htm := bodyText(e, e.HTMLBody)
	if strings.TrimSpace(htm) == "" || (len(e.HTMLBody) == 1 && e.HTMLBody[0].Type == "text/plain") {
		htm = "<pre>" + html.EscapeString(text) + "</pre>"
	}
	d.TextBody = strings.Join(header, "\n") + "\n\n" + text
	d.HTMLBody = "<div>" + strings.ReplaceAll(html.EscapeString(strings.Join(header, "\n")), "\n", "<br>") + "</div><br>" + htm
	for _, att := range e.Attachments {
		d.Attachments = append(d.Attachments, jmap.DraftAttachment{BlobID: att.BlobID, Type: att.Type, Name: att.Name})
	}
	_, err = c.submitDraft(ctx, d)
	return err
}
