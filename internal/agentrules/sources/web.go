package sources

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"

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
		at, _ := url.Parse(address)
		title, text = htmlToText(body, at)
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
