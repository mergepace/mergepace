package web

import (
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/config"
)

// The /privacy and /terms pages (trust design, section 13): text the server
// operator provides in two files named in the server's own file
// (privacy_file, terms_file). When a file is set, the page shows it and
// sign-in and the footer link to it; when not, the page answers 404 and
// nothing links to it. The wording is the operator's: Mergepace only shows
// it. The text is Markdown, shown the way the guide is (nothing in it runs).

// maxLegalBytes is the largest text file a page reads.
const maxLegalBytes = 256 << 10

// legalDoc is one operator file's text, read at start, and its page as
// last shown (rendered for the docs address then in force).
type legalDoc struct {
	name, title, src string

	mu      sync.Mutex
	outside string   // the docs address page was rendered for
	page    *docPage // nil until first shown
}

// loadLegal reads the files cfg names, once, at start. A file that can't be
// read stops the server, saying which one and what to do. The pages are
// rendered when shown (legalDoc.pageFor), so their links follow the docs
// address in force then.
func loadLegal(cfg config.Config) (map[string]*legalDoc, error) {
	out := map[string]*legalDoc{}
	for _, f := range []struct{ name, key, title, path string }{
		{"privacy", "privacy_file", "Privacy", cfg.PrivacyFile},
		{"terms", "terms_file", "Terms", cfg.TermsFile},
	} {
		path := strings.TrimSpace(f.path)
		if path == "" {
			continue
		}
		src, err := readLegal(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.key, err)
		}
		out[f.name] = &legalDoc{name: f.name, title: f.title, src: src}
	}
	return out, nil
}

// pageFor is l's page with its links to docs outside the guide going to
// outside (Server.docsOutside; "" shows them as text), rendered again only
// when outside changes.
func (l *legalDoc) pageFor(outside string) *docPage {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.page != nil && l.outside == outside {
		return l.page
	}
	p := renderDoc(l.name, l.src, docLinker(l.name, map[string]bool{}, outside))
	p.Title = l.title
	if l.name == "privacy" {
		// Section 13: the privacy page links to what Mergepace keeps.
		p.Body += template.HTML(`<section><p><a href="/docs/what-mergepace-keeps">What Mergepace keeps</a>: each kind of data, why, and for how long.</p></section>`)
	}
	l.page, l.outside = p, outside
	return p
}

// readLegal reads one operator file, refusing one that is missing, empty or
// too big.
func readLegal(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s doesn't exist. Check the path, or take the setting out of the server's file for no page", path)
		}
		return "", fmt.Errorf("can't read %s (%v). Check that the server may read it, or take the setting out of the server's file for no page", path, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLegalBytes+1))
	if err != nil {
		return "", fmt.Errorf("can't read %s (%v). Check that it is a text file the server may read", path, err)
	}
	if len(b) > maxLegalBytes {
		return "", fmt.Errorf("%s is bigger than %d KB. Shorten it", path, maxLegalBytes>>10)
	}
	if strings.TrimSpace(string(b)) == "" {
		return "", fmt.Errorf("%s is empty. Write the text, or take the setting out of the server's file for no page", path)
	}
	return string(b), nil
}

// legalPage serves /privacy or /terms: no sign-in, the same text for
// everyone. The header is openPageData's, as on /docs (#2169).
func (s *Server) legalPage(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l := s.legal[name]
		if l == nil {
			s.notFound(w, r)
			return
		}
		p := l.pageFor(s.docsOutside())
		d := s.openPageData(r)
		d.Title, d.Doc = p.Title, &docView{Page: p}
		s.render(w, "docs", "layout.html", d)
	}
}

// openPageData starts the page data for a page anyone may open without
// signing in (/docs, /privacy, /terms), so these pages can't drift apart.
// The header is every page's (headerFor), so whoever is signed in keeps
// their links, Organizations included. Behind the server's password,
// someone who hasn't typed it gets the public header: no "Signed in", no
// account menu, no Organizations link (fail closed).
func (s *Server) openPageData(r *http.Request) pageData {
	d := pageData{Head: s.publicHeader(), Help: "/docs"}
	if s.Auth != nil || s.UIToken == "" || s.pwSignedIn(r) {
		d.Head, d.User, d.Admin = s.headerFor(r), s.user(r), s.serverAdmin(r)
	}
	d.Head.Report = s.reportURL(r)
	return d
}
