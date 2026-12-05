package connector

import (
	"context"
	"strings"
	"testing"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

func TestSubjectCommand(t *testing.T) {
	c, _, _, portal := outgoingFixture(t)
	reply := c.cmdSubject(context.Background(), portal, "  Garden party ")
	if portal.Metadata.(*PortalMetadata).NextSubject != "Garden party" || !strings.Contains(reply, "Garden party") {
		t.Errorf("reply %q meta %+v", reply, portal.Metadata)
	}
	c.cmdSubject(context.Background(), portal, "")
	if portal.Metadata.(*PortalMetadata).NextSubject != "" {
		t.Error("empty subject must clear it")
	}
}

func TestSendFromCommand(t *testing.T) {
	c, _, _, portal := outgoingFixture(t)
	ctx := context.Background()
	if reply := c.cmdSendFrom(ctx, portal, "stranger@example.com"); !strings.Contains(reply, "not one of your") {
		t.Errorf("unknown address accepted: %q", reply)
	}
	c.cmdSendFrom(ctx, portal, "Alias@Example.org")
	if portal.Metadata.(*PortalMetadata).Chosen != "alias@example.org" {
		t.Errorf("chosen %+v", portal.Metadata)
	}
	if reply := c.cmdSendFrom(ctx, portal, ""); !strings.Contains(reply, "me@example.org") || !strings.Contains(reply, "alias@example.org") {
		t.Errorf("list %q", reply)
	}
}

func TestSendNowAndCancelCommands(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	if reply := c.cmdSendNow(ctx, portal); !strings.Contains(reply, "Nothing") {
		t.Errorf("empty send-now %q", reply)
	}
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "hi"))
	c.cmdSendNow(ctx, portal)
	_, _ = c.HandleMatrixMessage(ctx, matrixMsg(portal, "scrap this"))
	if reply := c.cmdCancel(ctx, portal); !strings.Contains(reply, "1") {
		t.Errorf("cancel %q", reply)
	}
	if len(fm.sent) != 1 {
		t.Errorf("sent %d", len(fm.sent))
	}
}

// Ruling 19: forward sends the email itself, with its attachments.
func TestForward(t *testing.T) {
	ctx := context.Background()
	c, fm, _, portal := outgoingFixture(t)
	e := htmlEmail("E1", "<p>The tickets</p>")
	e.TextBody = []jmap.BodyPart{{PartID: "2", Type: "text/plain"}}
	e.BodyValues["2"] = jmap.BodyValue{Value: "The tickets"}
	e.Attachments = []jmap.BodyPart{{BlobID: "Bpdf", Type: "application/pdf", Name: "tickets.pdf"}}
	fm.addEmail(e)
	if err := c.forwardEmail(ctx, portal, "E1", "carol@example.net"); err != nil {
		t.Fatal(err)
	}
	d := fm.sent[0]
	if d.Subject != "Fwd: Plans for Thursday" || d.To[0].Email != "carol@example.net" || len(d.InReplyTo) != 0 {
		t.Errorf("forward %+v", d)
	}
	if !strings.Contains(d.TextBody, "Forwarded message") || !strings.Contains(d.TextBody, "From: bob@example.net") || !strings.Contains(d.TextBody, "The tickets") {
		t.Errorf("body %q", d.TextBody)
	}
	if len(d.Attachments) != 1 || d.Attachments[0].BlobID != "Bpdf" {
		t.Errorf("attachments %+v", d.Attachments)
	}
	if err := c.forwardEmail(ctx, portal, "E1", "not an address"); err == nil {
		t.Error("bad target accepted")
	}
}
