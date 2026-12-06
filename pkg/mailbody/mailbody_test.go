package mailbody

import (
	"os"
	"strings"
	"testing"
)

func load(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var both = Options{StripQuotes: true, StripSignatures: true}

func expect(t *testing.T, label, got string, want, notWant []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: missing %q in:\n%s", label, w, got)
		}
	}
	for _, w := range notWant {
		if strings.Contains(got, w) {
			t.Errorf("%s: should not contain %q in:\n%s", label, w, got)
		}
	}
}

func TestGmailReply(t *testing.T) {
	b := FromHTML(load(t, "gmail_reply.html"), both)
	expect(t, "html", b.HTML,
		[]string{"Sounds good", "<strong>Thursday</strong>", `<a href="https://example.com/plans.pdf">plans</a>`, "<ul>", "<li>floor one</li>"},
		[]string{"Are we still on", "wrote:", "Alice Example<br", "555-0100", "<img", "gmail", "style=", "<div"})
	expect(t, "text", b.Text,
		[]string{"Sounds good, see you Thursday at 3.", "- floor one", "plans (https://example.com/plans.pdf)"},
		[]string{"Are we still on", "Example Co"})
	if b.QuoteStripped == false || b.SignatureStripped == false {
		t.Errorf("flags %+v", b)
	}
}

func TestGmailReplyKeepsQuotesWhenAsked(t *testing.T) {
	b := FromHTML(load(t, "gmail_reply.html"), Options{StripSignatures: true})
	expect(t, "html", b.HTML, []string{"Are we still on", "<blockquote>"}, []string{"Example Co"})
	b = FromHTML(load(t, "gmail_reply.html"), Options{StripQuotes: true})
	expect(t, "html", b.HTML, []string{"Example Co"}, []string{"Are we still on"})
}

func TestOutlookReply(t *testing.T) {
	b := FromHTML(load(t, "outlook_reply.html"), both)
	expect(t, "html", b.HTML,
		[]string{"Hi Alice,", "The invoice is attached.", "Carol"},
		[]string{"Could you send", "From:", "Sent:", "CONFIDENTIALITY", "track.example.org", "MsoNormal", "Carol Accountant", "p.MsoNormal{"})
	if strings.Count(b.HTML, "<p></p>") > 0 {
		t.Errorf("empty paragraphs left: %s", b.HTML)
	}
}

func TestAppleReply(t *testing.T) {
	b := FromHTML(load(t, "apple_reply.html"), both)
	expect(t, "html", b.HTML, []string{"book the table", "Dad"}, []string{"Dinner Saturday", "wrote:", "Sent from my iPhone"})
}

func TestThunderbirdReply(t *testing.T) {
	b := FromHTML(load(t, "thunderbird_reply.html"), both)
	expect(t, "html", b.HTML, []string{"second option", "<em>spreadsheet</em>"}, []string{"Which option", "Erin Example wrote", "Dave Example"})
}

func TestNewsletterSanitized(t *testing.T) {
	b := FromHTML(load(t, "newsletter.html"), both)
	expect(t, "html", b.HTML,
		[]string{"<h1>December update</h1>", "<strong>three</strong>", `<a href="https://example.com/blog">Read more</a>`},
		[]string{"<script", "alert(1)", "px.gif", "<img", "<table", "<td>"})
}

func TestDataTableKept(t *testing.T) {
	b := FromHTML(`<p>Totals:</p><table><tr><th>Item</th><th>Cost</th></tr><tr><td>Paint</td><td>$40</td></tr></table>`, both)
	expect(t, "html", b.HTML, []string{"<table>", "<th>Item</th>", "<td>$40</td>"}, nil)
}

func TestPlainReply(t *testing.T) {
	b := FromText(load(t, "plain_reply.txt"), both)
	expect(t, "text", b.Text,
		[]string{"Thanks, that works for me.", "555-0104"},
		[]string{"Can we talk", "wrote:", "Grace Example", "confidential", ">"})
	expect(t, "html", b.HTML, []string{"Thanks, that works for me.<br>"}, []string{"Grace"})
	b = FromText(load(t, "plain_reply.txt"), Options{})
	expect(t, "untouched", b.Text, []string{"Can we talk", "Grace Example"}, nil)
}

func TestPlainOriginalMessage(t *testing.T) {
	b := FromText(load(t, "plain_original_message.txt"), both)
	if strings.TrimSpace(b.Text) != "Approved." {
		t.Errorf("got %q", b.Text)
	}
}

func TestNothingLeftFallsBack(t *testing.T) {
	// A reply that is only a quote keeps its quote rather than going blank.
	b := FromHTML(`<blockquote type="cite"><p>only quoted</p></blockquote>`, both)
	if !strings.Contains(b.Text, "only quoted") {
		t.Errorf("blank result for an all-quote body: %+v", b)
	}
}

func TestEscapesText(t *testing.T) {
	b := FromText("a <b> & c", both)
	if b.HTML != "a &lt;b&gt; &amp; c" {
		t.Errorf("got %q", b.HTML)
	}
}

func TestReferencedCIDs(t *testing.T) {
	cids := ReferencedCIDs(`<p><img src="cid:logo@x"><img src="CID:photo1"></p>`)
	if !cids["logo@x"] || !cids["photo1"] || len(cids) != 2 {
		t.Errorf("cids %v", cids)
	}
}

func TestKeptCIDsExcludeQuotedImages(t *testing.T) {
	// A Fastmail reply re-embeds the quoted message's pictures as cid parts.
	src := `<div>Love it <img src="cid:mine@x"></div>` +
		`<div>On Thu, Alice wrote:</div><blockquote type="cite"><p>Look <img src="cid:quoted@x"></p></blockquote>`
	b := FromHTML(src, both)
	if !b.CIDs["mine@x"] || b.CIDs["quoted@x"] {
		t.Errorf("kept cids %v, want only mine@x", b.CIDs)
	}
	if strings.Contains(b.HTML, "<img") {
		t.Errorf("images are attachments, not inline html: %s", b.HTML)
	}
	b = FromHTML(src, Options{})
	if !b.CIDs["mine@x"] || !b.CIDs["quoted@x"] {
		t.Errorf("with quotes kept, cids %v", b.CIDs)
	}
}

func TestHasContent(t *testing.T) {
	for src, want := range map[string]bool{
		"":                              false,
		" \n\t":                         false,
		"<div></div>":                   false,
		"<div><br></div>":               false,
		"<p>&nbsp;</p><!-- x -->":       false,
		`<div class="signature"></div>`: false,
		"<html><head><title>Hi</title><style>p{}</style></head><body><br></body></html>": false,
		"<div>ok</div>":                     true,
		`<p><img src="cid:a1"></p>`:         true,
		"plain text, no tags":               true,
		`<div class="signature">Gray</div>`: true,
	} {
		if got := HasContent(src); got != want {
			t.Errorf("HasContent(%q) = %v, want %v", src, got, want)
		}
	}
}
