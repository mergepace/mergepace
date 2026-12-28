package sources

import (
	"context"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode"

	"github.com/mergepace/mergepace/internal/integration"
)

// webName is the registered name of the web page source.
const webName = "web"

// Web reads a page on the web (an https address) as text. Its calls go
// through integration.Client, so private addresses are refused and
// redirects aren't followed. Its version is a hash of the text, and it is
// read once a day to find changes.
type Web struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
}

var (
	webOnce   sync.Once
	webShared *integration.Client
)

func (w *Web) client() *integration.Client {
	if w != nil && w.Client != nil {
		return w.Client
	}
	webOnce.Do(func() {
		webShared = &integration.Client{Name: webName, Title: "The web page", Health: &integration.Health{}}
	})
	return webShared
}

func init() { Default.Register(&Web{}) }

// Name is "web".
func (*Web) Name() string { return webName }

// Changes: a web page can't tell Mergepace, so it is read once a day.
func (*Web) Changes() Changes { return ChangesDaily }

// Spec describes the source. The address is the reference's own, so there
// are no options to fill in.
func (*Web) Spec() integration.Spec {
	return integration.Spec{
		Name: webName, Title: "Web page", Tagline: "A public page on the web",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/web.md",
	}
}

var errWebAddress = errors.New("That isn't a web page address. Use one that starts with https://, like https://example.com/handbook.")

// Check accepts an https address with a host and no sign-in in it.
func (*Web) Check(address string) error {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || len(address) > 2000 {
		return errWebAddress
	}
	if u.User != nil {
		return errors.New("Take the user name and password out of the address: a page that needs a sign-in can't be read here.")
	}
	return nil
}

// Read fetches the page and reduces it to text.
func (w *Web) Read(ctx context.Context, address string) (Doc, error) {
	if err := w.Check(address); err != nil {
		return Doc{}, err
	}
	address = strings.TrimSpace(address)
	resp, err := w.client().Do(ctx, integration.Request{URL: address})
	if err != nil {
		return Doc{}, w.elsewhere(address, err)
	}
	switch {
	case resp.Status == http.StatusNotFound || resp.Status == http.StatusGone:
		return Doc{}, errors.New("There is no page at this address. Check it for a mistake.")
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return Doc{}, errors.New("The page isn't public: it needs a sign-in, so Mergepace can't read it.")
	case resp.Status < 200 || resp.Status > 299:
		return Doc{}, fmt.Errorf("The page answered with status %d. Check the address, and that the page is public.", resp.Status)
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	body := string(resp.Body)
	var title, text string
	switch kind {
	case "", "text/html", "application/xhtml+xml":
		title, text = HTMLToText(body)
	case "text/plain", "text/markdown":
		text = strings.TrimSpace(body)
	default:
		return Doc{}, ErrNotText
	}
	if title == "" {
		if u, err := url.Parse(address); err == nil {
			title = u.Hostname()
		}
	}
	return Doc{Title: title, Text: text, Version: VersionOf(text)}, nil
}

// movedSays and movedEnd are around the new address of a page that moved
// (MovedTo).
const (
	movedSays = "This page moved to "
	movedEnd  = " for good. Mergepace never follows a move by itself."
)

// elsewhere is err, in words that help when the page sends its visitors to
// another address: for good, with that address, or only now, which is what
// most pages that need a sign-in do.
func (w *Web) elsewhere(address string, err error) error {
	var e *integration.Error
	if !errors.As(err, &e) || e.Location == "" {
		return err
	}
	from, _ := url.Parse(address)
	to, perr := from.Parse(e.Location)
	if e.Status != http.StatusMovedPermanently && e.Status != http.StatusPermanentRedirect || perr != nil || w.Check(to.String()) != nil || to.String() == address {
		return errors.New("This page sends its visitors to another address, often to sign in first. Give the address of the page itself.")
	}
	return errors.New(movedSays + to.String() + movedEnd)
}

// MovedTo is the new address in what a read said of a page that moved, "" for
// anything else.
func MovedTo(problem string) string {
	_, rest, ok := strings.Cut(problem, movedSays)
	to, _, whole := strings.Cut(rest, movedEnd)
	if !ok || !whole || (&Web{}).Check(to) != nil {
		return ""
	}
	return to
}

// skipped are the elements whose content isn't part of the page's text.
var skipped = map[string]bool{"script": true, "style": true, "noscript": true, "svg": true, "template": true}

// blocks are the elements that start a new line.
var blocks = map[string]bool{"p": true, "div": true, "br": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "nav": true, "ul": true, "ol": true, "table": true, "tr": true, "pre": true, "blockquote": true, "hr": true, "li": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true}

// HTMLToText reduces an HTML page to its title and its text as Markdown:
// headings as "#", list items as "-", paragraphs apart, no scripts or
// styles. It reads the page as text and runs nothing in it.
func HTMLToText(page string) (title, text string) {
	var out strings.Builder
	lower := strings.ToLower(page)
	skip := ""
	for i := 0; i < len(page); {
		lt := strings.IndexByte(page[i:], '<')
		if lt < 0 {
			if skip == "" {
				out.WriteString(html.UnescapeString(page[i:]))
			}
			break
		}
		if skip == "" {
			out.WriteString(html.UnescapeString(page[i : i+lt]))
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
		tag := lower[i+1 : gt]
		closing := strings.HasPrefix(tag, "/")
		name := strings.TrimPrefix(tag, "/")
		if n := strings.IndexFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); n >= 0 {
			name = name[:n]
		}
		i = gt + 1
		switch {
		case skip != "":
			if closing && name == skip {
				skip = ""
			}
		case name == "title" && !closing && title == "":
			if end := strings.Index(lower[i:], "</title"); end >= 0 {
				title = strings.Join(strings.Fields(html.UnescapeString(page[i:i+end])), " ")
			}
			skip = "title"
			if end := strings.Index(lower[i:], "</title"); end >= 0 {
				i += end
			}
		case skipped[name] && !closing:
			skip = name
			// Jump to the closing tag: a script's text may hold "<" and quotes.
			if end := strings.Index(lower[i:], "</"+name); end >= 0 {
				i += end
			} else {
				i = len(page)
			}
		case len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6':
			out.WriteString("\n" + gap + "\n")
			if !closing {
				out.WriteString(strings.Repeat("#", int(name[1]-'0')) + " ")
			}
		case name == "li" && !closing:
			out.WriteString("\n- ")
		case blocks[name]:
			out.WriteString("\n")
			if name == "p" {
				out.WriteString(gap + "\n")
			}
		}
	}
	return title, tidy(out.String())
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

// gap marks a paragraph break (a heading or a paragraph), as a line of its
// own for tidy; other line breaks make no blank line.
const gap = "\x00"

// tidy squeezes spaces, trims each line and keeps a blank line only at a gap.
func tidy(s string) string {
	var out []string
	blank := true
	for _, line := range strings.Split(s, "\n") {
		isGap := strings.Contains(line, gap)
		line = strings.Join(strings.FieldsFunc(strings.ReplaceAll(line, gap, ""), unicode.IsSpace), " ")
		if line == "" || line == "-" {
			if isGap && !blank {
				out = append(out, "")
				blank = true
			}
			continue
		}
		out = append(out, line)
		blank = false
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
