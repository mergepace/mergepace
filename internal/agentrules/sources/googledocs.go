package sources

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// googleDocsName is the registered name of the Google Docs source.
const googleDocsName = "googledocs"

// The scope option and the secret, as the Spec names them.
const (
	// GoogleDocsScope lists the documents a connection may read.
	GoogleDocsScope = "documents"
	// GoogleDocsKey is the service account's key (the JSON file Google gives).
	GoogleDocsKey = "service_account"
)

// The addresses of Google's services. A key's own token address is never
// used: the file comes from a person, so it can't point Mergepace elsewhere.
const (
	googleDocsAPI   = "https://docs.googleapis.com"
	googleTokenURL  = "https://oauth2.googleapis.com/token"
	googleReadScope = "https://www.googleapis.com/auth/documents.readonly"
)

// docIDRe is a Google document's ID: the long part of its address.
var docIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,100}$`)

// docURLRe finds the ID in the address of a document.
var docURLRe = regexp.MustCompile(`^https://docs\.google\.com/document/(?:u/\d+/)?d/([A-Za-z0-9_-]{20,100})(?:[/?#].*)?$`)

// GoogleDocs reads a Google Doc as Markdown, with a Google service account
// that the owner shared the documents with (read-only). It reads only the
// documents a connection's scope names, one call each, and never searches
// the account. Its version is the document's own revision ID, and it is
// read once a day to find changes.
//
// The registered one has no key: build one per connection with
// NewGoogleDocs.
type GoogleDocs struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// APIURL and TokenURL are Google's addresses; tests point them at a
	// fake.
	APIURL, TokenURL string

	email string
	keyID string
	key   *rsa.PrivateKey

	mu     sync.Mutex
	token  string
	expiry time.Time
	now    func() time.Time
}

var (
	googleOnce   sync.Once
	googleShared *integration.Client
)

func (g *GoogleDocs) client() *integration.Client {
	if g != nil && g.Client != nil {
		return g.Client
	}
	googleOnce.Do(func() {
		googleShared = &integration.Client{Name: googleDocsName, Title: "Google", Health: &integration.Health{}}
	})
	return googleShared
}

func init() { Default.Register(&GoogleDocs{}) }

// Connected is true once a service account key is set.
func (g *GoogleDocs) Connected() bool { return g != nil && g.key != nil }

// Name is "googledocs".
func (*GoogleDocs) Name() string { return googleDocsName }

// Changes: Mergepace reads a document once a day (Drive's change
// notifications may replace that later).
func (*GoogleDocs) Changes() Changes { return ChangesDaily }

// Spec describes the source: the documents a connection may read, and the
// service account's key.
func (*GoogleDocs) Spec() integration.Spec {
	return integration.Spec{
		Name: googleDocsName, Title: "Google Docs", Tagline: "Documents shared with a Google service account",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/googledocs.md",
		Scope: []integration.Option{{
			Key: GoogleDocsScope, Label: "Documents", Kind: integration.OptionList,
			Help: "The documents Mergepace may read, one per line, each as its ID: the long part of its address between /d/ and /edit.",
			Validate: func(v string) error {
				if !docIDRe.MatchString(strings.TrimSpace(v)) {
					return errors.New("give each document by its ID: the long part of its address between /d/ and /edit")
				}
				return nil
			},
		}},
		Reaches: googleReaches,
		Secrets: []integration.SecretSpec{{
			Key: GoogleDocsKey, Label: "Service account key",
			Help: "The JSON key of a Google service account. Share each document with the account's email as a viewer; it needs no other access.",
		}},
	}
}

// googleReaches places each call: a document read reaches that document;
// getting a token reaches the document it is for (so a connection that may
// reach nothing doesn't even sign in).
func googleReaches(r integration.Request) (integration.Reach, bool) {
	u, err := url.Parse(r.URL)
	if err != nil || (r.Method != "" && r.Method != http.MethodGet && r.Method != http.MethodPost) {
		return integration.Reach{}, false
	}
	if id, ok := strings.CutPrefix(u.Path, "/v1/documents/"); ok && r.Method != http.MethodPost && docIDRe.MatchString(id) {
		return integration.Reach{Key: GoogleDocsScope, Entry: id}, true
	}
	if r.Method == http.MethodPost && strings.HasSuffix(u.Path, "/token") && docIDRe.MatchString(u.Query().Get("for")) {
		return integration.Reach{Key: GoogleDocsScope, Entry: u.Query().Get("for")}, true
	}
	return integration.Reach{}, false
}

// NewGoogleDocs makes the source for one connection from its secrets (keyed
// as the Spec names them), calling Google through client. It reaches nothing
// yet. It fails, in plain words and without repeating the key, on a key it
// can't use.
func NewGoogleDocs(secrets map[string]string, client *integration.Client) (*GoogleDocs, error) {
	for k := range secrets {
		if k != GoogleDocsKey {
			return nil, fmt.Errorf("the Google Docs source has no secret %q: remove it", k)
		}
	}
	var f struct {
		Type        string `json:"type"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		PrivateID   string `json:"private_key_id"`
	}
	bad := errors.New("the service account key isn't the JSON file Google gave you: make a new key for the service account (type JSON) and paste the whole file")
	if json.Unmarshal([]byte(secrets[GoogleDocsKey]), &f) != nil || f.ClientEmail == "" || f.Type != "service_account" {
		return nil, bad
	}
	block, _ := pem.Decode([]byte(f.PrivateKey))
	if block == nil {
		return nil, bad
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, bad
	}
	return &GoogleDocs{Client: client, email: f.ClientEmail, keyID: f.PrivateID, key: key}, nil
}

var errGoogleAddress = errors.New("That isn't a Google document. Use its address, like https://docs.google.com/document/d/<ID>/edit, or just its ID.")

// docID is the ID in a document's address, or the ID itself.
func (*GoogleDocs) docID(address string) (string, bool) {
	a := strings.TrimSpace(address)
	if docIDRe.MatchString(a) {
		return a, true
	}
	if m := docURLRe.FindStringSubmatch(a); m != nil && len(a) <= 2000 {
		return m[1], true
	}
	return "", false
}

// Check accepts a Google Docs address or a document ID. Sheets and Slides
// aren't read yet, and it says so.
func (g *GoogleDocs) Check(address string) error {
	if _, ok := g.docID(address); ok {
		return nil
	}
	if a := strings.TrimSpace(address); strings.HasPrefix(a, "https://docs.google.com/spreadsheets/") || strings.HasPrefix(a, "https://docs.google.com/presentation/") {
		return errors.New("Only Google Docs can be read for now, not Sheets or Slides. Use the address of a document, like https://docs.google.com/document/d/<ID>/edit.")
	}
	return errGoogleAddress
}

func (g *GoogleDocs) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// UseToken gives the source a token that is good until expiry, so it signs
// in only after that. Tests use it to look at a read on its own.
func (g *GoogleDocs) UseToken(token string, expiry time.Time) {
	g.mu.Lock()
	g.token, g.expiry = token, expiry
	g.mu.Unlock()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// accessToken is a read-only token for the service account, kept in memory
// until it expires. doc is the document it is for (the scope check).
func (g *GoogleDocs) accessToken(ctx context.Context, doc string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	if g.token != "" && now.Before(g.expiry.Add(-time.Minute)) {
		// The document call that follows is checked against the scope too.
		return g.token, nil
	}
	tokenURL := g.TokenURL
	if tokenURL == "" {
		tokenURL = googleTokenURL
	}
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": g.keyID})
	claims, _ := json.Marshal(map[string]any{"iss": g.email, "scope": googleReadScope, "aud": googleTokenURL, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	signing := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("Mergepace couldn't sign in to Google with this service account key: make a new key and connect it again.")
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {signing + "." + b64(sig)}}
	resp, err := g.client().Do(ctx, integration.Request{
		Method: http.MethodPost, URL: integration.WithQuery(tokenURL, "for", doc), Idempotent: true,
		Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
		Body:   []byte(form.Encode()),
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if resp.Status < 200 || resp.Status > 299 || json.Unmarshal(resp.Body, &out) != nil || out.Token == "" {
		return "", errors.New("Google didn't accept this service account key. Check that the key wasn't deleted and the Google Docs API is on for its project, or make a new key.")
	}
	if out.Expires <= 0 || out.Expires > 3600 {
		out.Expires = 3600
	}
	g.token, g.expiry = out.Token, now.Add(time.Duration(out.Expires)*time.Second)
	return g.token, nil
}

// Read reads one document as Markdown. Its title is the document's.
func (g *GoogleDocs) Read(ctx context.Context, address string) (Doc, error) {
	id, ok := g.docID(address)
	if !ok {
		return Doc{}, g.Check(address)
	}
	if g.key == nil {
		return Doc{}, errors.New("Google Docs isn't connected here yet: connect a Google service account first.")
	}
	token, err := g.accessToken(ctx, id)
	if err != nil {
		return Doc{}, err
	}
	api := g.APIURL
	if api == "" {
		api = googleDocsAPI
	}
	resp, err := g.client().Do(ctx, integration.Request{
		URL:    strings.TrimRight(api, "/") + "/v1/documents/" + id,
		Header: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		return Doc{}, err
	}
	switch {
	case resp.Status == http.StatusNotFound || resp.Status == http.StatusForbidden:
		return Doc{}, fmt.Errorf("Google says this account can't open the document. Share it with %s as a viewer, and check the address.", g.email)
	case resp.Status < 200 || resp.Status > 299:
		return Doc{}, fmt.Errorf("Google answered with status %d. Try again later.", resp.Status)
	}
	var d gDoc
	if json.Unmarshal(resp.Body, &d) != nil {
		return Doc{}, errors.New("Google's answer wasn't a document Mergepace can read. Check the address.")
	}
	text := d.markdown()
	version := d.RevisionID
	if version == "" {
		version = VersionOf(text)
	}
	return Doc{Title: strings.TrimSpace(d.Title), Text: text, Version: version}, nil
}

// The parts of Google's document that are read; the rest (images, comments,
// styles, suggestions) is dropped.
type gDoc struct {
	Title      string `json:"title"`
	RevisionID string `json:"revisionId"`
	Lists      map[string]struct {
		ListProperties struct {
			NestingLevels []struct {
				GlyphType string `json:"glyphType"`
			} `json:"nestingLevels"`
		} `json:"listProperties"`
	} `json:"lists"`
	Body struct {
		Content []gElement `json:"content"`
	} `json:"body"`
}

type gElement struct {
	Paragraph *gParagraph `json:"paragraph"`
	Table     *struct {
		Rows []struct {
			Cells []struct {
				Content []gElement `json:"content"`
			} `json:"tableCells"`
		} `json:"tableRows"`
	} `json:"table"`
}

type gParagraph struct {
	Elements []struct {
		TextRun *struct {
			Content string `json:"content"`
		} `json:"textRun"`
	} `json:"elements"`
	Style struct {
		Named string `json:"namedStyleType"`
	} `json:"paragraphStyle"`
	Bullet *struct {
		ListID  string `json:"listId"`
		Nesting int    `json:"nestingLevel"`
	} `json:"bullet"`
}

// text is a paragraph's words on one line.
func (p *gParagraph) text() string {
	var b strings.Builder
	for _, e := range p.Elements {
		if e.TextRun != nil {
			b.WriteString(e.TextRun.Content)
		}
	}
	return strings.Join(strings.Fields(strings.NewReplacer("\v", " ", " ", " ").Replace(b.String())), " ")
}

// markdown is the document as Markdown: headings, lists and tables kept.
func (d *gDoc) markdown() string {
	var out []string
	for _, e := range d.Body.Content {
		switch {
		case e.Paragraph != nil:
			if line, ok := d.paragraph(e.Paragraph); ok {
				out = append(out, line)
			}
		case e.Table != nil:
			var rows []string
			for i, r := range e.Table.Rows {
				cells := make([]string, len(r.Cells))
				for j, c := range r.Cells {
					var parts []string
					for _, ce := range c.Content {
						if ce.Paragraph != nil {
							if t := ce.Paragraph.text(); t != "" {
								parts = append(parts, t)
							}
						}
					}
					cells[j] = strings.ReplaceAll(strings.Join(parts, " "), "|", `\|`)
				}
				rows = append(rows, "| "+strings.Join(cells, " | ")+" |")
				if i == 0 {
					rows = append(rows, "|"+strings.Repeat(" --- |", len(cells)))
				}
			}
			if len(rows) > 0 {
				out = append(out, "\x00"+strings.Join(rows, "\n"))
			}
		}
	}
	// A blank line between blocks, none inside a list.
	var b strings.Builder
	prevList := false
	for i, line := range out {
		isList := strings.HasPrefix(strings.TrimLeft(line, " "), "- ") || strings.HasPrefix(strings.TrimLeft(line, " "), "1. ")
		line = strings.TrimPrefix(line, "\x00")
		if i > 0 {
			if isList && prevList {
				b.WriteString("\n")
			} else {
				b.WriteString("\n\n")
			}
		}
		b.WriteString(line)
		prevList = isList
	}
	return strings.TrimSpace(b.String())
}

// paragraph is one paragraph as a Markdown line; ok is false for an empty one.
func (d *gDoc) paragraph(p *gParagraph) (string, bool) {
	t := p.text()
	if t == "" {
		return "", false
	}
	if p.Bullet != nil {
		mark := "-"
		if l, ok := d.Lists[p.Bullet.ListID]; ok {
			n := l.ListProperties.NestingLevels
			if i := p.Bullet.Nesting; i >= 0 && i < len(n) && n[i].GlyphType != "" && n[i].GlyphType != "GLYPH_TYPE_UNSPECIFIED" {
				mark = "1."
			}
		}
		return strings.Repeat("  ", min(max(p.Bullet.Nesting, 0), 8)) + mark + " " + t, true
	}
	style := p.Style.Named
	switch {
	case style == "TITLE":
		return "# " + t, true
	case style == "SUBTITLE":
		return "## " + t, true
	case strings.HasPrefix(style, "HEADING_"):
		if n, err := strconv.Atoi(strings.TrimPrefix(style, "HEADING_")); err == nil && n >= 1 && n <= 6 {
			return strings.Repeat("#", n) + " " + t, true
		}
	}
	return t, true
}
