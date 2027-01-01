package sources

import (
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// An HTML page as the text agents read: Markdown that keeps what carries
// meaning (headings, lists and their numbers, tables, code as it was
// written, where a link goes) and leaves out what is around the text
// (menus, headers, footers, scripts). The page is read as text; nothing in
// it runs.

// HTMLToText reduces an HTML page to its title and its text as Markdown.
// A link keeps its address when that is a whole one (https://...).
func HTMLToText(page string) (title, text string) { return htmlToText(page, nil) }

var (
	titleRe = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title`)
	// unread are the parts whose content is never the page's text.
	unread = regexp.MustCompile(`(?is)<script\b.*?</script\s*>|<style\b.*?</style\s*>|<noscript\b.*?</noscript\s*>|<template\b.*?</template\s*>|<svg\b.*?</svg\s*>|<title\b.*?</title\s*>|<!--.*?-->`)
	mainRe = regexp.MustCompile(`(?is)<main\b[^>]*>(.*)</main\s*>`)
)

// htmlToText is HTMLToText for the page at base, whose own links ("/docs")
// then keep their address too.
//
// A page that marks its main part gives that part alone. Where leaving out
// menus, headers and footers leaves nothing, they are kept: some text is
// better than none.
func htmlToText(page string, base *url.URL) (title, text string) {
	page = strings.NewReplacer(gap, "", fenceMark, "", indentMark, "").Replace(page)
	if m := titleRe.FindStringSubmatch(page); m != nil {
		title = oneLine(html.UnescapeString(m[1]))
	}
	page = unread.ReplaceAllString(page, "")
	if m := mainRe.FindStringSubmatch(page); m != nil {
		if text = renderHTML(m[1], base, true); text != "" {
			return title, text
		}
	}
	if text = renderHTML(page, base, false); text == "" {
		text = (&htmlWriter{base: base, all: true}).render(page)
	}
	return title, text
}

func renderHTML(page string, base *url.URL, main bool) string {
	w := &htmlWriter{base: base}
	if main {
		w.inside = 1
	}
	return w.render(page)
}

// The marks a page's text is built with, made into lines by tidy. They are
// taken out of the page first, so nothing in it can write one.
const (
	// gap marks a paragraph break (a heading or a paragraph), as a line of
	// its own; other line breaks make no blank line.
	gap = "\x00"
	// fenceMark is around the number of a code block, which takes its place.
	fenceMark = "\x01"
	// indentMark is one space a line starts with.
	indentMark = "\x02"
)

// skipped are the elements whose content isn't part of the page's text.
var skipped = map[string]bool{"script": true, "style": true, "noscript": true, "svg": true, "template": true, "title": true}

// around are the elements around a page's text: menus and buttons anywhere,
// headers and footers when they aren't an article's own (below).
var around = map[string]bool{"nav": true, "button": true, "header": true, "footer": true}

// blocks are the elements that start a new line.
var blocks = map[string]bool{"p": true, "div": true, "br": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "nav": true, "table": true, "tr": true, "td": true, "th": true, "blockquote": true, "hr": true,
	"dl": true, "dt": true, "dd": true, "figure": true, "figcaption": true, "details": true, "summary": true, "aside": true}

// htmlList is one list the text is in: its kind, the number of its last
// item and how far its items' text stands in.
type htmlList struct {
	ordered bool
	n, in   int
}

// htmlWriter writes one page's text.
type htmlWriter struct {
	base *url.URL
	// all keeps menus, headers and footers.
	all bool
	// inside is how many main parts and articles the text is in.
	inside int

	out    []byte
	lists  []htmlList
	fences []string
	// bare is true right after a list item's or heading's mark (written at
	// mark), until some text follows: the blocks it starts with open no new
	// line.
	bare bool
	mark int
	// link is where the link now open started and where it goes; href is
	// "" outside one.
	link int
	href string
}

func (w *htmlWriter) render(page string) string {
	page = tablesToMarkdown(page, w.base)
	lower := strings.ToLower(page)
	skip, nested := "", 0
	for i := 0; i < len(page); {
		lt := strings.IndexByte(page[i:], '<')
		if lt < 0 {
			if skip == "" {
				w.text(html.UnescapeString(page[i:]))
			}
			break
		}
		if skip == "" {
			w.text(html.UnescapeString(page[i : i+lt]))
		}
		i += lt
		if strings.HasPrefix(page[i:], "<!--") {
			end := strings.Index(page[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		gt := tagEnd(page, i)
		if gt < 0 {
			break
		}
		tag := page[i+1 : gt]
		name, closing := tagName(lower[i+1 : gt])
		i = gt + 1
		switch {
		case skip != "":
			switch {
			case name != skip:
			case closing:
				if nested--; nested == 0 {
					skip = ""
				}
			default:
				nested++
			}
		case skipped[name] && !closing:
			// Jump past the closing tag: a script's text may hold "<" and quotes.
			if i = after(lower, i, "</"+name); i < len(page) {
				i++
			}
		case around[name] && !closing && !w.all && (w.inside == 0 || name == "nav" || name == "button"):
			skip, nested = name, 1
		case name == "pre" && !closing:
			end := strings.Index(lower[i:], "</pre")
			if end < 0 {
				end = len(page) - i
			}
			w.code(tag, page[i:i+end])
			i += end
		default:
			w.tag(name, tag, closing)
		}
	}
	w.settle()
	return w.tidy()
}

// after is where the tag that starts with close, the first at or after i,
// ends; the end of the page without one.
func after(lower string, i int, close string) int {
	at := strings.Index(lower[i:], close)
	if at < 0 {
		return len(lower)
	}
	end := strings.IndexByte(lower[i+at:], '>')
	if end < 0 {
		return len(lower)
	}
	return i + at + end
}

// tagName is the name of a tag ("h2", in lower case) and whether it closes
// one.
func tagName(tag string) (name string, closing bool) {
	name, closing = strings.CutPrefix(tag, "/")
	if n := strings.IndexFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); n >= 0 {
		name = name[:n]
	}
	return name, closing
}

// text writes a page's text: a line break in it is a space, as a browser
// shows it.
func (w *htmlWriter) text(s string) {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	if w.bare && strings.TrimSpace(s) != "" {
		w.bare = false
	}
	w.out = append(w.out, s...)
}

// settle ends a mark: one no text followed goes.
func (w *htmlWriter) settle() {
	if w.bare {
		w.out = w.out[:w.mark]
	}
	w.bare = false
}

// indent is how far the text of the list items it is in stands in.
func (w *htmlWriter) indent() int {
	if len(w.lists) == 0 {
		return 0
	}
	return w.lists[len(w.lists)-1].in
}

// line starts a new line; apart is one with a blank line before it, except
// in a list.
func (w *htmlWriter) line(apart bool) {
	if w.bare {
		return
	}
	if apart && len(w.lists) == 0 {
		w.out = append(w.out, "\n"+gap...)
	}
	w.out = append(w.out, "\n"+strings.Repeat(indentMark, w.indent())...)
}

// tag writes what a tag other than code means for the text.
func (w *htmlWriter) tag(name, tag string, closing bool) {
	switch {
	case name == "a":
		w.endLink()
		if m := hrefRe.FindStringSubmatch(tag); m != nil && !closing {
			w.link, w.href = len(w.out), strings.TrimSpace(html.UnescapeString(m[1]+m[2]+m[3]))
		}
	case len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6':
		w.settle()
		w.line(true)
		if !closing {
			w.mark = len(w.out)
			w.out = append(w.out, strings.Repeat("#", int(name[1]-'0'))+" "...)
			w.bare = true
		}
	case name == "ul" || name == "ol":
		if closing && len(w.lists) > 0 {
			w.lists = w.lists[:len(w.lists)-1]
		}
		w.settle()
		w.line(false)
		if !closing {
			l := htmlList{ordered: name == "ol", in: w.indent()}
			if m := startRe.FindStringSubmatch(tag); m != nil && l.ordered {
				n, _ := strconv.Atoi(m[1])
				l.n = n - 1
			}
			w.lists = append(w.lists, l)
		}
	case name == "li":
		w.settle()
		if closing {
			w.line(false)
			return
		}
		w.item()
	case blocks[name]:
		if name == "article" || name == "main" {
			if closing {
				w.inside = max(w.inside-1, 0)
			} else {
				w.inside++
			}
		}
		w.line(name == "p")
	}
}

// item starts a list item: "- " or its number.
func (w *htmlWriter) item() {
	mark, in := "- ", 0
	if n := len(w.lists); n > 0 {
		l := &w.lists[n-1]
		if n > 1 {
			in = w.lists[n-2].in
		}
		if l.ordered {
			l.n++
			mark = strconv.Itoa(l.n) + ". "
		}
		l.in = in + len(mark)
	}
	w.mark = len(w.out)
	w.out = append(w.out, "\n"+strings.Repeat(indentMark, in)+mark...)
	w.bare = true
}

var (
	hrefRe  = regexp.MustCompile(`(?is)\shref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	startRe = regexp.MustCompile(`(?is)\sstart\s*=\s*["']?(\d{1,6})`)
)

// endLink puts the address of the link that ends here after its text:
// [text](address). One around more than a line of text, with no text, or to
// a place in the page or anything but a web page, leaves its text alone; a
// heading's own "#" goes.
func (w *htmlWriter) endLink() {
	href, at := w.href, w.link
	w.href = ""
	if href == "" || at > len(w.out) {
		return
	}
	raw := string(w.out[at:])
	said := strings.TrimSpace(raw)
	if said == "" || strings.ContainsAny(said, "\n"+gap+fenceMark) {
		return
	}
	if strings.HasPrefix(href, "#") {
		if !strings.ContainsFunc(said, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			w.out = w.out[:at]
		}
		return
	}
	to, err := url.Parse(href)
	if err != nil {
		return
	}
	if w.base != nil {
		to = w.base.ResolveReference(to)
	}
	if to.Scheme != "https" && to.Scheme != "http" || to.Host == "" || to.String() == said {
		return
	}
	address := strings.NewReplacer("(", "%28", ")", "%29").Replace(to.String())
	lead, trail, _ := strings.Cut(raw, said)
	w.out = append(w.out[:at], lead+"["+said+"]("+address+")"+trail...)
}

var (
	codeLangRe = regexp.MustCompile(`(?i)(?:\blanguage-|\bdata-language\s*=\s*["']?)([a-z0-9+#_-]{1,30})`)
	codeTagRe  = regexp.MustCompile(`^\s*<code\b[^>]*>`)
)

// code writes a <pre> (its tag and what is in it) as a code block: every
// line as it was, indentation included.
func (w *htmlWriter) code(tag, body string) {
	text := strings.Trim(codeText(body), "\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	lang := ""
	if m := codeLangRe.FindStringSubmatch(tag + " " + codeTagRe.FindString(body)); m != nil {
		lang = m[1]
	}
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	w.settle()
	w.line(true)
	w.out = append(w.out, fenceMark+strconv.Itoa(len(w.fences))+fenceMark...)
	w.fences = append(w.fences, fence+lang+"\n"+text+"\n"+fence)
	w.line(true)
}

// codeText is the text in a <pre>: its tags (colours, line boxes) taken out.
// A box of its own is a line, for pages that write each line in one.
func codeText(body string) string {
	var out strings.Builder
	ended := true
	write := func(s string) {
		if s != "" {
			out.WriteString(s)
			ended = strings.HasSuffix(s, "\n")
		}
	}
	for body != "" {
		lt := strings.IndexByte(body, '<')
		if lt < 0 {
			write(html.UnescapeString(body))
			break
		}
		write(html.UnescapeString(body[:lt]))
		gt := tagEnd(body, lt)
		if gt < 0 {
			break
		}
		switch name, closing := tagName(strings.ToLower(body[lt+1 : gt])); {
		case name == "br":
			write("\n")
		case closing && blocks[name] && !ended:
			write("\n")
		}
		body = body[gt+1:]
	}
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(out.String())
}

// tagEnd is where the tag that starts at page[i] ends (its ">", not one
// inside quotes), or -1.
func tagEnd(page string, i int) int {
	var quote byte
	for j := i + 1; j < len(page); j++ {
		switch c := page[j]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return j
		}
	}
	return -1
}

// tidy makes the lines: it squeezes spaces, trims each line, keeps a blank
// line only at a gap and puts the code blocks in.
func (w *htmlWriter) tidy() string {
	var out []string
	blank := true
	for _, line := range strings.Split(string(w.out), "\n") {
		isGap := strings.Contains(line, gap)
		in := strings.Repeat(" ", strings.Count(line, indentMark))
		line = oneLine(strings.NewReplacer(gap, "", indentMark, "").Replace(line))
		if line == "" {
			if isGap && !blank {
				out = append(out, "")
				blank = true
			}
			continue
		}
		if n, err := strconv.Atoi(strings.Trim(line, fenceMark)); err == nil && strings.HasPrefix(line, fenceMark) && n < len(w.fences) {
			line = strings.ReplaceAll(w.fences[n], "\n", "\n"+in)
		}
		out = append(out, in+line)
		blank = false
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var (
	tableRe = regexp.MustCompile(`(?is)<table\b[^>]*>|</table\s*>`)
	rowRe   = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr\s*>`)
	cellRe  = regexp.MustCompile(`(?is)<(?:td|th)\b[^>]*>(.*?)</(?:td|th)\s*>`)
	// laidOut is what a table of data doesn't hold: a heading or code. Such
	// a table places parts of the page.
	laidOut = regexp.MustCompile(`(?is)<(?:h[1-6]|pre)\b`)
)

// tablesToMarkdown writes each table of data in page as a Markdown table, so
// a row stays one line and its cells stay apart. A table that only places
// parts of the page (one column, other tables, headings or code in it) stays
// as it is, and is read as the blocks it holds.
func tablesToMarkdown(page string, base *url.URL) string {
	type open struct {
		out   strings.Builder
		holds bool // another table
	}
	stack := []*open{{}}
	at := 0
	for _, m := range tableRe.FindAllStringIndex(page, -1) {
		top := stack[len(stack)-1]
		top.out.WriteString(page[at:m[0]])
		at = m[1]
		if page[m[0]+1] != '/' {
			top.holds = true
			stack = append(stack, &open{})
			continue
		}
		if len(stack) == 1 {
			continue
		}
		stack = stack[:len(stack)-1]
		in := top.out.String()
		md, ok := "", false
		if !top.holds && !laidOut.MatchString(in) {
			md, ok = tableToMarkdown(in, base)
		}
		if ok {
			// Escaped, because it is read as HTML again; <br> keeps its lines.
			in = "<p></p>" + strings.ReplaceAll(html.EscapeString(md), "\n", "<br>") + "<p></p>"
		} else {
			in = "<div>" + in + "</div>"
		}
		stack[len(stack)-1].out.WriteString(in)
	}
	stack[len(stack)-1].out.WriteString(page[at:])
	var all strings.Builder
	for _, o := range stack { // one never closed is read as it stands
		all.WriteString(o.out.String())
	}
	return all.String()
}

// tableToMarkdown is the rows of a table as a Markdown table; ok is false
// when no row has two cells.
func tableToMarkdown(in string, base *url.URL) (md string, ok bool) {
	var lines []string
	for _, row := range rowRe.FindAllStringSubmatch(in, -1) {
		cells := cellRe.FindAllStringSubmatch(row[1], -1)
		if len(cells) == 0 {
			continue
		}
		ok = ok || len(cells) > 1
		parts := make([]string, len(cells))
		for i, c := range cells {
			parts[i] = strings.ReplaceAll(oneLine((&htmlWriter{base: base, all: true}).render(c[1])), "|", `\|`)
		}
		lines = append(lines, "| "+strings.Join(parts, " | ")+" |")
		if len(lines) == 1 {
			lines = append(lines, "|"+strings.Repeat(" --- |", len(cells)))
		}
	}
	return strings.Join(lines, "\n"), ok
}
