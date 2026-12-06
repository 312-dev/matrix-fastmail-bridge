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

// Package mailbody turns an email body into a Matrix message body (ruling
// 7): quoted history, signatures and legal footers removed, formatting kept
// as the HTML subset Matrix allows. Trimming is heuristic, which is why the
// bridge always attaches the original as well.
package mailbody

import (
	"html"
	"regexp"
	"strings"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type Options struct {
	StripQuotes     bool
	StripSignatures bool
}

type Body struct {
	// HTML is a Matrix formatted_body.
	HTML string
	// Text is the plain body.
	Text string

	QuoteStripped     bool
	SignatureStripped bool

	// CIDs are the Content-IDs of the pictures left in the cleaned body.
	// A picture referenced only inside stripped quoted history is absent.
	CIDs map[string]bool
}

var (
	attributionRe = regexp.MustCompile(`(?is)^(on|am|le|el)\s.{4,300}\s(wrote|schrieb|a écrit|escribió)\s?:$`)
	sentFromRe    = regexp.MustCompile(`(?i)^(sent from my \w+|sent from (outlook|mail) for \w+|get outlook for \w+)\.?$`)
	legalRe       = regexp.MustCompile(`(?is)(confidentiality notice|intended (solely )?for the (use of the )?(addressee|intended recipient|named recipient)|if you are not the intended recipient|intended recipient\(s\)|(this|the) (e-?mail|message)[^.]{0,60}\b(is|are|may be)\b[^.]{0,40}\b(confidential|privileged)|privileged and confidential)`)
	originalMsgRe = regexp.MustCompile(`(?i)^-{2,}\s*original message\s*-{2,}$`)
	cidRe         = regexp.MustCompile(`(?i)src\s*=\s*["']?cid:([^"'\s>]+)`)
	spaceRe       = regexp.MustCompile(`[ \t\r\n\f\x{00a0}]+`)
)

// ReferencedCIDs lists the Content-IDs an HTML body shows inline.
func ReferencedCIDs(src string) map[string]bool {
	out := map[string]bool{}
	for _, m := range cidRe.FindAllStringSubmatch(src, -1) {
		out[strings.Trim(m[1], "<>")] = true
	}
	return out
}

// HasContent reports whether an HTML body shows anything: text other than
// whitespace, or a picture or embedded object. Empty tags, line breaks,
// styles and an empty signature wrapper are not content.
func HasContent(src string) bool {
	if strings.TrimSpace(src) == "" {
		return false
	}
	doc, err := nethtml.Parse(strings.NewReader(src))
	if err != nil {
		return true
	}
	return showsSomething(findBody(doc))
}

func showsSomething(n *nethtml.Node) bool {
	switch n.Type {
	case nethtml.TextNode:
		return strings.TrimSpace(n.Data) != ""
	case nethtml.ElementNode:
		switch n.DataAtom {
		case atom.Head, atom.Script, atom.Style, atom.Title, atom.Template, atom.Noscript:
			return false
		case atom.Img, atom.Svg, atom.Video, atom.Object, atom.Embed, atom.Iframe, atom.Hr:
			return true
		}
	case nethtml.CommentNode, nethtml.DoctypeNode:
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if showsSomething(c) {
			return true
		}
	}
	return false
}

// FromHTML cleans an HTML body.
func FromHTML(src string, opt Options) Body {
	b := fromHTML(src, opt)
	if strings.TrimSpace(b.Text) == "" && (opt.StripQuotes || opt.StripSignatures) {
		// Nothing but quote or signature: keep it rather than send nothing.
		return fromHTML(src, Options{})
	}
	return b
}

func fromHTML(src string, opt Options) Body {
	doc, err := nethtml.Parse(strings.NewReader(src))
	if err != nil {
		return FromText(src, opt)
	}
	root := findBody(doc)
	// Pictures stay through quote stripping so the ones left can be listed,
	// then go with the rest of the junk before rendering.
	removeJunkExcept(root, atom.Img)
	var b Body
	if opt.StripQuotes {
		b.QuoteStripped = stripHTMLQuotes(root)
	}
	b.CIDs = keptCIDs(root)
	removeJunk(root)
	if opt.StripSignatures {
		b.SignatureStripped = stripHTMLSignatures(root)
	}
	r := &renderer{}
	r.children(root)
	b.HTML = tidyHTML(r.out.String())
	t := &textRenderer{}
	t.children(root)
	b.Text = tidyText(t.out.String())
	return b
}

func findBody(n *nethtml.Node) *nethtml.Node {
	if n.Type == nethtml.ElementNode && n.DataAtom == atom.Body {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if b := findBody(c); b != nil {
			return b
		}
	}
	if n.Type == nethtml.DocumentNode {
		return n
	}
	return nil
}

func attr(n *nethtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *nethtml.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if strings.EqualFold(c, class) {
			return true
		}
	}
	return false
}

func remove(n *nethtml.Node) {
	if n.Parent != nil {
		n.Parent.RemoveChild(n)
	}
}

// removeFrom removes n and everything after it in document order, up to
// root.
func removeFrom(n, root *nethtml.Node) {
	for cur := n; cur != nil && cur != root; cur = cur.Parent {
		for next := cur.NextSibling; next != nil; {
			after := next.NextSibling
			remove(next)
			next = after
		}
	}
	remove(n)
}

func textOf(n *nethtml.Node) string {
	var b strings.Builder
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(spaceRe.ReplaceAllString(b.String(), " "))
}

var junkTags = map[atom.Atom]bool{
	atom.Head: true, atom.Script: true, atom.Style: true, atom.Title: true, atom.Meta: true,
	atom.Link: true, atom.Img: true, atom.Svg: true, atom.Object: true, atom.Iframe: true,
	atom.Form: true, atom.Input: true, atom.Button: true, atom.Select: true, atom.Textarea: true,
	atom.Noscript: true, atom.Template: true,
}

// removeJunk drops comments, scripts, styles and images. Pictures are shown
// as attachments; remote images (tracking pixels, logos) are not fetched.
func removeJunk(n *nethtml.Node) {
	removeJunkExcept(n, 0)
}

// removeJunkExcept is removeJunk sparing one kind of element.
func removeJunkExcept(n *nethtml.Node, keep atom.Atom) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch {
		case c.Type == nethtml.CommentNode || c.Type == nethtml.DoctypeNode:
			remove(c)
		case c.Type == nethtml.ElementNode && junkTags[c.DataAtom] && c.DataAtom != keep:
			remove(c)
		default:
			removeJunkExcept(c, keep)
		}
		c = next
	}
}

// keptCIDs lists the cid: pictures still below n.
func keptCIDs(n *nethtml.Node) map[string]bool {
	out := map[string]bool{}
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode && n.DataAtom == atom.Img {
			src := strings.TrimSpace(attr(n, "src"))
			if len(src) > 4 && strings.EqualFold(src[:4], "cid:") {
				out[strings.Trim(src[4:], "<>")] = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

// walkElements calls fn on every element below n, children before their
// parent so the smallest match is found first. fn returns true when it
// removed the element.
func walkElements(n *nethtml.Node, fn func(*nethtml.Node) bool) bool {
	any := false
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.ElementNode {
			if walkElements(c, fn) {
				any = true
			}
			if c.Parent != nil && fn(c) {
				any = true
			}
		}
		c = next
	}
	return any
}

func isQuoteContainer(n *nethtml.Node) bool {
	if n.DataAtom == atom.Blockquote && (strings.EqualFold(attr(n, "type"), "cite") || hasClass(n, "gmail_quote") || hasClass(n, "protonmail_quote")) {
		return true
	}
	for _, class := range []string{"gmail_quote", "gmail_quote_container", "yahoo_quoted", "moz-cite-prefix", "gmail_attr", "protonmail_quote", "zmail_extra"} {
		if hasClass(n, class) {
			return true
		}
	}
	return false
}

// stripHTMLQuotes removes quoted history: client quote containers, the
// "On ... wrote:" line, and everything from an Outlook reply header or an
// "Original Message" divider onwards.
func stripHTMLQuotes(root *nethtml.Node) bool {
	removed := false
	var cut *nethtml.Node
	var findCut func(*nethtml.Node)
	findCut = func(n *nethtml.Node) {
		if cut != nil {
			return
		}
		if n.Type == nethtml.ElementNode {
			id := attr(n, "id")
			if id == "divRplyFwdMsg" || id == "appendonsend" || id == "x_divRplyFwdMsg" || hasClass(n, "OutlookMessageHeader") {
				cut = n
				return
			}
		}
		if n.Type == nethtml.TextNode && originalMsgRe.MatchString(strings.TrimSpace(n.Data)) {
			cut = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findCut(c)
		}
	}
	findCut(root)
	if cut != nil {
		removeFrom(cut, root)
		removed = true
	}
	if walkElements(root, func(n *nethtml.Node) bool {
		if isQuoteContainer(n) {
			remove(n)
			return true
		}
		return false
	}) {
		removed = true
	}
	if walkElements(root, func(n *nethtml.Node) bool {
		if isBlock(n) && attributionRe.MatchString(textOf(n)) {
			remove(n)
			return true
		}
		return false
	}) {
		removed = true
	}
	// A bare attribution text node right in the body (Apple Mail sometimes).
	for c := root.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.TextNode && attributionRe.MatchString(strings.TrimSpace(c.Data)) {
			remove(c)
			removed = true
		}
		c = next
	}
	return removed
}

func isSignatureContainer(n *nethtml.Node) bool {
	switch strings.ToLower(attr(n, "id")) {
	case "signature", "ms-outlook-mobile-signature", "x_signature", "ms-outlook-ios-signature":
		return true
	}
	if strings.EqualFold(attr(n, "data-smartmail"), "gmail_signature") {
		return true
	}
	for _, class := range []string{"gmail_signature", "gmail_signature_prefix", "moz-signature", "signature"} {
		if hasClass(n, class) {
			return true
		}
	}
	return false
}

// stripHTMLSignatures removes signature blocks, "Sent from my phone" lines,
// a "-- " delimiter and what follows it, and legal footers.
func stripHTMLSignatures(root *nethtml.Node) bool {
	removed := walkElements(root, func(n *nethtml.Node) bool {
		text := textOf(n)
		if isSignatureContainer(n) || (isBlock(n) && (sentFromRe.MatchString(text) || legalRe.MatchString(text))) {
			remove(n)
			return true
		}
		return false
	})
	var delim *nethtml.Node
	var find func(*nethtml.Node)
	find = func(n *nethtml.Node) {
		if delim != nil {
			return
		}
		if n.Type == nethtml.TextNode {
			if t := strings.TrimRight(n.Data, "\r\n"); t == "-- " || t == "--" || t == " -- " {
				delim = n
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(root)
	if delim != nil {
		removeFrom(delim, root)
		removed = true
	}
	for c := root.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.TextNode && sentFromRe.MatchString(strings.TrimSpace(c.Data)) {
			remove(c)
			removed = true
		}
		c = next
	}
	return removed
}

var blockTags = map[atom.Atom]bool{
	atom.Div: true, atom.P: true, atom.Section: true, atom.Article: true, atom.Header: true,
	atom.Footer: true, atom.Main: true, atom.Center: true, atom.Table: true, atom.Tbody: true,
	atom.Thead: true, atom.Tr: true, atom.Td: true, atom.Th: true, atom.Ul: true, atom.Ol: true,
	atom.Li: true, atom.Blockquote: true, atom.Pre: true, atom.H1: true, atom.H2: true,
	atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Hr: true, atom.Font: true,
	atom.Span: true, atom.Address: true,
}

func isBlock(n *nethtml.Node) bool {
	return n.Type == nethtml.ElementNode && blockTags[n.DataAtom]
}

// Tags kept as they are, and tags renamed, in the Matrix HTML subset.
var keepTags = map[atom.Atom]string{
	atom.B: "strong", atom.Strong: "strong", atom.I: "em", atom.Em: "em", atom.U: "u",
	atom.S: "del", atom.Strike: "del", atom.Del: "del", atom.Code: "code", atom.Pre: "pre",
	atom.Blockquote: "blockquote", atom.Ul: "ul", atom.Ol: "ol", atom.Li: "li", atom.P: "p",
	atom.H1: "h1", atom.H2: "h2", atom.H3: "h3", atom.H4: "h4", atom.H5: "h5", atom.H6: "h6",
	atom.Sup: "sup", atom.Sub: "sub",
	atom.Table: "table", atom.Thead: "thead", atom.Tbody: "tbody", atom.Tr: "tr", atom.Th: "th", atom.Td: "td",
}

// Layout wrappers that start a new line but carry no meaning of their own.
var lineTags = map[atom.Atom]bool{
	atom.Div: true, atom.Section: true, atom.Article: true, atom.Header: true, atom.Footer: true,
	atom.Main: true, atom.Center: true, atom.Address: true,
}

func safeHref(href string) string {
	href = strings.TrimSpace(href)
	lower := strings.ToLower(href)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:") {
		return href
	}
	return ""
}

type renderer struct {
	out   strings.Builder
	inPre int
}

var layoutTable = map[atom.Atom]bool{atom.Table: true, atom.Tbody: true, atom.Thead: true, atom.Tr: true, atom.Td: true, atom.Th: true}

// inDataTable reports whether a table element belongs to a table of data
// rather than layout. Newsletters lay out whole pages in nested tables,
// which are unwrapped; a data table has header cells or several columns,
// and only inline content in its cells.
func (r *renderer) inDataTable(n *nethtml.Node) bool {
	for n != nil && n.DataAtom != atom.Table {
		n = n.Parent
	}
	if n == nil {
		return false
	}
	hasHeader, maxCols, layout := false, 0, false
	var walk func(m *nethtml.Node, inCell bool)
	walk = func(m *nethtml.Node, inCell bool) {
		for c := m.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != nethtml.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Table:
				layout = true
			case atom.Th:
				hasHeader = true
			case atom.Tr:
				cols := 0
				for td := c.FirstChild; td != nil; td = td.NextSibling {
					if td.DataAtom == atom.Td || td.DataAtom == atom.Th {
						cols++
					}
				}
				maxCols = max(maxCols, cols)
			case atom.P, atom.Div, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Ul, atom.Ol, atom.Blockquote:
				if inCell {
					layout = true
				}
			}
			walk(c, inCell || c.DataAtom == atom.Td || c.DataAtom == atom.Th)
		}
	}
	walk(n, false)
	return !layout && (hasHeader || maxCols >= 2)
}

func (r *renderer) endsWithBreak() bool {
	s := r.out.String()
	return s == "" || strings.HasSuffix(s, "<br>") || strings.HasSuffix(s, ">") && blockEnd(s)
}

func blockEnd(s string) bool {
	for _, t := range []string{"</p>", "</ul>", "</ol>", "</li>", "</blockquote>", "</pre>", "</table>", "</h1>", "</h2>", "</h3>", "</h4>", "</h5>", "</h6>", "<hr>", "</tr>", "</td>", "</th>", "<ul>", "<ol>", "<li>", "<blockquote>", "<table>", "<tr>", "<td>", "<th>", "<thead>", "<tbody>", "</thead>", "</tbody>"} {
		if strings.HasSuffix(s, t) {
			return true
		}
	}
	return false
}

func (r *renderer) lineBreak() {
	if !r.endsWithBreak() {
		r.out.WriteString("<br>")
	}
}

func (r *renderer) children(n *nethtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.node(c)
	}
}

func (r *renderer) node(n *nethtml.Node) {
	switch n.Type {
	case nethtml.TextNode:
		if r.inPre > 0 {
			r.out.WriteString(html.EscapeString(n.Data))
			return
		}
		text := spaceRe.ReplaceAllString(n.Data, " ")
		if r.endsWithBreak() {
			text = strings.TrimLeft(text, " ")
		}
		r.out.WriteString(html.EscapeString(text))
		return
	case nethtml.ElementNode:
	default:
		r.children(n)
		return
	}
	switch {
	case n.DataAtom == atom.Br:
		r.out.WriteString("<br>")
	case n.DataAtom == atom.Hr:
		r.out.WriteString("<hr>")
	case n.DataAtom == atom.A:
		href := safeHref(attr(n, "href"))
		if href == "" {
			r.children(n)
			return
		}
		r.out.WriteString(`<a href="` + html.EscapeString(href) + `">`)
		r.children(n)
		r.out.WriteString("</a>")
	case layoutTable[n.DataAtom] && !r.inDataTable(n):
		r.lineBreak()
		r.children(n)
		r.lineBreak()
	case keepTags[n.DataAtom] != "":
		tag := keepTags[n.DataAtom]
		if n.DataAtom == atom.Pre {
			r.inPre++
			defer func() { r.inPre-- }()
		}
		if n.DataAtom == atom.Ol {
			if start := attr(n, "start"); start != "" && strings.Trim(start, "0123456789") == "" {
				r.out.WriteString(`<ol start="` + start + `">`)
				r.children(n)
				r.out.WriteString("</ol>")
				return
			}
		}
		r.out.WriteString("<" + tag + ">")
		r.children(n)
		r.out.WriteString("</" + tag + ">")
	case lineTags[n.DataAtom]:
		r.lineBreak()
		r.children(n)
		r.lineBreak()
	default:
		r.children(n)
	}
}

var (
	emptyParaRe = regexp.MustCompile(`<p>(\s|<br>)*</p>`)
	manyBrRe    = regexp.MustCompile(`(<br>\s*){3,}`)
	edgeBrRe    = regexp.MustCompile(`^(\s|<br>)+|(\s|<br>)+$`)
	brBlockRe   = regexp.MustCompile(`<br>(</?(p|ul|ol|li|blockquote|pre|table|h[1-6])>)`)
	blockBrRe   = regexp.MustCompile(`(</(p|ul|ol|blockquote|pre|table|h[1-6])>)<br>`)
)

func tidyHTML(s string) string {
	for i := 0; i < 3; i++ {
		s = emptyParaRe.ReplaceAllString(s, "")
		s = brBlockRe.ReplaceAllString(s, "$1")
		s = blockBrRe.ReplaceAllString(s, "$1")
		s = manyBrRe.ReplaceAllString(s, "<br><br>")
		s = strings.ReplaceAll(s, " <br>", "<br>")
	}
	return edgeBrRe.ReplaceAllString(s, "")
}

type textRenderer struct {
	out   strings.Builder
	inPre int
	lists []int
}

func (t *textRenderer) newline() {
	s := t.out.String()
	if s != "" && !strings.HasSuffix(s, "\n") {
		t.out.WriteString("\n")
	}
}

func (t *textRenderer) paragraph() {
	t.newline()
	if s := t.out.String(); s != "" && !strings.HasSuffix(s, "\n\n") {
		t.out.WriteString("\n")
	}
}

func (t *textRenderer) children(n *nethtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		t.node(c)
	}
}

func (t *textRenderer) node(n *nethtml.Node) {
	switch n.Type {
	case nethtml.TextNode:
		if t.inPre > 0 {
			t.out.WriteString(n.Data)
			return
		}
		text := spaceRe.ReplaceAllString(n.Data, " ")
		if s := t.out.String(); s == "" || strings.HasSuffix(s, "\n") {
			text = strings.TrimLeft(text, " ")
		}
		t.out.WriteString(text)
		return
	case nethtml.ElementNode:
	default:
		t.children(n)
		return
	}
	switch n.DataAtom {
	case atom.Br:
		t.out.WriteString("\n")
	case atom.Hr:
		t.newline()
		t.out.WriteString("---\n")
	case atom.A:
		before := t.out.Len()
		t.children(n)
		label := strings.TrimSpace(t.out.String()[before:])
		if href := safeHref(attr(n, "href")); href != "" && !strings.HasPrefix(strings.ToLower(href), "mailto:") && label != href {
			t.out.WriteString(" (" + href + ")")
		}
	case atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Table, atom.Blockquote:
		t.paragraph()
		t.children(n)
		t.paragraph()
	case atom.Pre:
		t.paragraph()
		t.inPre++
		t.children(n)
		t.inPre--
		t.paragraph()
	case atom.Ul, atom.Ol:
		t.newline()
		start := 0
		if n.DataAtom == atom.Ol {
			start = 1
		}
		t.lists = append(t.lists, start)
		t.children(n)
		t.lists = t.lists[:len(t.lists)-1]
		t.newline()
	case atom.Li:
		t.newline()
		if len(t.lists) > 0 && t.lists[len(t.lists)-1] > 0 {
			n := t.lists[len(t.lists)-1]
			t.out.WriteString(itoa(n) + ". ")
			t.lists[len(t.lists)-1]++
		} else {
			t.out.WriteString("- ")
		}
		t.children(n)
		t.newline()
	case atom.Tr, atom.Div, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Center, atom.Address:
		t.newline()
		t.children(n)
		t.newline()
	case atom.Td, atom.Th:
		t.children(n)
		t.out.WriteString(" ")
	default:
		t.children(n)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

var (
	trailingSpaceRe = regexp.MustCompile(`[ \t]+\n`)
	manyNewlineRe   = regexp.MustCompile(`\n{3,}`)
)

func tidyText(s string) string {
	s = trailingSpaceRe.ReplaceAllString(s, "\n")
	s = manyNewlineRe.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// FromText cleans a plain text body.
func FromText(src string, opt Options) Body {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	var b Body
	if opt.StripQuotes {
		lines, b.QuoteStripped = stripTextQuotes(lines)
	}
	if opt.StripSignatures {
		var stripped bool
		lines, stripped = stripTextSignatures(lines)
		b.SignatureStripped = stripped
	}
	b.Text = tidyText(strings.Join(lines, "\n"))
	if b.Text == "" && strings.TrimSpace(src) != "" {
		b = Body{Text: tidyText(src)}
	}
	b.HTML = strings.ReplaceAll(html.EscapeString(b.Text), "\n", "<br>")
	return b
}

func stripTextQuotes(lines []string) ([]string, bool) {
	removed := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if originalMsgRe.MatchString(t) ||
			(strings.HasPrefix(t, "________________________________") && i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "From:")) {
			lines = lines[:i]
			removed = true
			break
		}
	}
	out := lines[:0:0]
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, ">") {
			removed = true
			continue
		}
		if attributionRe.MatchString(t) {
			removed = true
			continue
		}
		// An attribution wrapped onto a second line.
		if i+1 < len(lines) && strings.HasPrefix(t, "On ") && attributionRe.MatchString(t+" "+strings.TrimSpace(lines[i+1])) {
			removed = true
			i++
			continue
		}
		out = append(out, lines[i])
	}
	return out, removed
}

func stripTextSignatures(lines []string) ([]string, bool) {
	removed := false
	for i, l := range lines {
		if l == "-- " || l == "--" {
			lines = lines[:i]
			removed = true
			break
		}
	}
	out := lines[:0:0]
	for _, l := range lines {
		if sentFromRe.MatchString(strings.TrimSpace(l)) {
			removed = true
			continue
		}
		out = append(out, l)
	}
	// Legal footers: trailing paragraphs that read like a disclaimer.
	paras := strings.Split(strings.Join(out, "\n"), "\n\n")
	for len(paras) > 1 && legalRe.MatchString(strings.Join(strings.Fields(paras[len(paras)-1]), " ")) {
		paras = paras[:len(paras)-1]
		removed = true
	}
	return strings.Split(strings.Join(paras, "\n\n"), "\n"), removed
}
