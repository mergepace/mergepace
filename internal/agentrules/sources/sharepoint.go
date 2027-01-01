package sources

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// sharePointName is the registered name of the SharePoint source.
const sharePointName = "sharepoint"

// The Microsoft addresses the source uses unless a test says otherwise.
const (
	graphURL = "https://graph.microsoft.com/v1.0"
	loginURL = "https://login.microsoftonline.com"
	// sharePointBody is the most bytes of one answer read: a Word file is
	// bigger than the shared client's default.
	sharePointBody = 8 << 20
	// maxXMLBytes bounds the text of a Word file once unzipped.
	maxXMLBytes = 16 << 20
)

// SharePoint reads Word files, text files and pages in Microsoft 365
// (SharePoint and OneDrive), or a folder of them, as Markdown, through
// Microsoft Graph with a Microsoft Entra app that has the narrowest read
// permission (Sites.Selected, or Files.Read for the chosen items).
//
// Every call is made for one address the level names and goes through
// integration.Client, so a connection's Guard (its sites, and the
// repositories it may serve) is checked before anything is sent. The
// version is the item's eTag.
type SharePoint struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Connection gives the connection a read goes through (options tenant
	// and client_id, scope sites, secret client_secret), opened for that
	// read only. The registered source has none; internal/docconnect reads
	// through a workspace's connection with a copy that has one (Through).
	Connection Opener
	// GraphURL and LoginURL are Microsoft's addresses; tests point them at
	// a fake.
	GraphURL, LoginURL string
	// Notifications is set when the connection's change notifications are
	// set up (see CheckNotification): Mergepace is then told of changes and
	// doesn't read once a day.
	Notifications bool
	// Now is the clock; time.Now when nil.
	Now func() time.Time

	mu    sync.Mutex
	token string
	until time.Time
	// tokenFor is who the token was made for (never shown): a changed
	// connection signs in again.
	tokenFor string
}

var _ Through = (*SharePoint)(nil)

var (
	spOnce   sync.Once
	spShared *integration.Client
)

func (s *SharePoint) client() *integration.Client {
	if s != nil && s.Client != nil {
		return s.Client
	}
	spOnce.Do(func() {
		spShared = &integration.Client{Name: sharePointName, Title: "SharePoint", MaxBody: sharePointBody, Health: &integration.Health{}}
	})
	return spShared
}

func (s *SharePoint) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SharePoint) graph() string {
	if s.GraphURL != "" {
		return strings.TrimRight(s.GraphURL, "/")
	}
	return graphURL
}

func (s *SharePoint) login() string {
	if s.LoginURL != "" {
		return strings.TrimRight(s.LoginURL, "/")
	}
	return loginURL
}

func init() { Default.Register(&SharePoint{}) }

// Connected is true once a connection is set; the registered source has none.
func (s *SharePoint) Connected() bool { return s != nil && s.Connection != nil }

// Through is a copy of s that reads through open's connection, with client
// (nil keeps s's).
func (s *SharePoint) Through(client *integration.Client, open Opener) DocSource {
	out := &SharePoint{Connection: open}
	if s != nil {
		out.Client, out.GraphURL, out.LoginURL, out.Notifications, out.Now = s.Client, s.GraphURL, s.LoginURL, s.Notifications, s.Now
	}
	if client != nil {
		out.Client = client
	}
	return out
}

// Within says, with no call, whether the address lies on one of conn's
// sites. A short link is refused before that: which site it is on can't be
// told without a call.
func (*SharePoint) Within(conn integration.Connection, address string) error {
	u, err := parseSPAddress(address)
	if err != nil {
		return err
	}
	site := siteOf(u)
	for _, entry := range strings.Split(conn.Scope[sitesKey], "\n") {
		if strings.EqualFold(strings.Trim(strings.TrimSpace(entry), "/"), site) {
			return nil
		}
	}
	return fmt.Errorf("This connection may not read %s. An admin of the workspace can add it to the connection's sites.", site)
}

// Entry is the site conn must list to read address: the one it is on. A
// short link is refused, as by Within.
func (*SharePoint) Entry(_ integration.Connection, address string) (string, string, error) {
	u, err := parseSPAddress(address)
	if err != nil {
		return "", "", err
	}
	return sitesKey, siteOf(u), nil
}

// Name is "sharepoint".
func (*SharePoint) Name() string { return sharePointName }

// Changes: Microsoft tells Mergepace when change notifications are set up,
// otherwise the source is read once a day.
func (s *SharePoint) Changes() Changes {
	if s != nil && s.Notifications {
		return ChangesEvent
	}
	return ChangesDaily
}

// Spec describes the source: the Entra app it signs in as and the sites it
// may read.
func (*SharePoint) Spec() integration.Spec {
	return integration.Spec{
		Name: sharePointName, Title: "SharePoint and OneDrive", Tagline: "Word files and pages in Microsoft 365",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/sharepoint.md",
		Options: []integration.Option{
			{Key: "tenant", Label: "Directory (tenant) ID", Help: "From your Microsoft Entra app's overview page.", Kind: integration.OptionText},
			{Key: "client_id", Label: "Application (client) ID", Help: "From your Microsoft Entra app's overview page.", Kind: integration.OptionText},
		},
		Scope: []integration.Option{
			{Key: sitesKey, Label: "Sites", Help: "The sites Mergepace may read, one per line, like contoso.sharepoint.com/sites/handbook.", Kind: integration.OptionList},
		},
		Reaches: spReaches,
		Secrets: []integration.SecretSpec{
			{Key: "client_secret", Label: "Client secret", Help: "A client secret of the Entra app. Give the app read access (Sites.Selected, or Files.Read) to the chosen items only."},
		},
	}
}

// spConnKey carries the connection a read was opened with, for that read.
type spConnKey struct{}

func withSPConn(ctx context.Context, c integration.Connection) context.Context {
	return context.WithValue(ctx, spConnKey{}, c)
}

// sitesKey is the scope option that lists the sites.
const sitesKey = "sites"

// siteHeader tells the scope check which site a sign-in is for.
const siteHeader = "X-Mergepace-Site"

var errSPAddress = errors.New("That isn't a SharePoint or OneDrive address. Copy the address of a document, page or folder from your browser, like https://contoso.sharepoint.com/sites/handbook/Shared%20Documents/Rules.docx.")

// Check accepts an https address on a Microsoft 365 host with no sign-in in it.
func (*SharePoint) Check(address string) error {
	_, err := parseSPAddress(address)
	return err
}

// Hosts is whether only SharePoint can read the file or page at u.
func (*SharePoint) Hosts(u *url.URL) bool {
	_, err := parseSPAddress(u.String())
	return err == nil
}

func parseSPAddress(address string) (*url.URL, error) {
	address = strings.TrimSpace(address)
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || len(address) > 2000 {
		return nil, errSPAddress
	}
	host := strings.ToLower(u.Hostname())
	if host == "1drv.ms" {
		return nil, errSPShortLink
	}
	if host != "onedrive.live.com" && !strings.HasSuffix(host, ".sharepoint.com") {
		return nil, errSPAddress
	}
	if u.User != nil {
		return nil, errors.New("Take the user name and password out of the address: Mergepace signs in with the connection, not with the address.")
	}
	if ambiguousPath(address, u) {
		return nil, errSPAmbiguous
	}
	return u, nil
}

var errSPShortLink = errors.New("Open it and copy the address from your browser: a short link (1drv.ms) doesn't say which site the document is on.")

var errSPAmbiguous = errors.New("That address has a part SharePoint could read as another place (\"..\", a backslash or an encoded slash). Copy the address of the document, page or folder from your browser's address bar instead.")

// ambiguousPath is whether the address could name a different site from the
// one siteOf reads from it: a "." or ".." segment (plain or encoded), a
// backslash, an encoded slash or backslash, or a control character. Microsoft
// resolves the address, not Mergepace, so such an address is refused (fail
// closed).
func ambiguousPath(address string, u *url.URL) bool {
	for _, r := range address {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	for _, r := range u.Path {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	raw := u.EscapedPath()
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return true
	}
	for _, p := range []string{raw, u.Path} {
		for _, seg := range strings.Split(p, "/") {
			if dec, err := url.PathUnescape(seg); err != nil || strings.Trim(dec, " ") == "." || strings.Trim(dec, " ") == ".." {
				return true
			}
		}
	}
	return false
}

// shareID is how Graph names an address: "u!" and its base64url.
func shareID(address string) string {
	return "u!" + base64.RawURLEncoding.EncodeToString([]byte(strings.TrimSpace(address)))
}

// siteOf is the scope entry an address falls under: its host, and for a
// site, team or personal site its first two path parts, e.g.
// "contoso.sharepoint.com/sites/handbook". Lower case.
func siteOf(u *url.URL) string {
	host := strings.ToLower(u.Host)
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 {
		switch strings.ToLower(parts[0]) {
		case "sites", "teams", "personal":
			return host + "/" + strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1])
		}
	}
	return host
}

// spReaches places each call in the scope: the sign-in reaches the site it is made for, a call under /shares/<id>/ reaches
// the site of the address <id> names, a file download reaches the site its
// address is on, a search or list of a site's files (spDriveSite) that
// site. Anything else
// is refused.
func spReaches(r integration.Request) (integration.Reach, bool) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return integration.Reach{}, false
	}
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	switch {
	case method == http.MethodPost && strings.HasSuffix(u.Path, "/oauth2/v2.0/token"):
		// The sign-in is made to read one site, which it says in a header
		// Microsoft ignores, so the scope is checked before any call.
		site := r.Header.Get(siteHeader)
		return integration.Reach{Key: sitesKey, Entry: site}, site != ""
	case method != http.MethodGet:
		return integration.Reach{}, false
	case strings.HasSuffix(u.Path, "/_layouts/15/download.aspx"):
		return integration.Reach{Key: sitesKey, Entry: siteOf(u)}, true
	}
	if site, ok := spDriveSite(u); ok {
		return integration.Reach{Key: sitesKey, Entry: site}, true
	}
	_, rest, ok := strings.Cut(u.EscapedPath(), "/shares/")
	if !ok {
		return integration.Reach{}, false
	}
	id, tail, _ := strings.Cut(rest, "/")
	switch tail {
	case "driveItem", "driveItem/children", "listItem":
	default:
		return integration.Reach{}, false
	}
	raw, ok := strings.CutPrefix(id, "u!")
	if !ok {
		return integration.Reach{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return integration.Reach{}, false
	}
	target, err := url.Parse(string(b))
	if err != nil || target.Host == "" {
		return integration.Reach{}, false
	}
	return integration.Reach{Key: sitesKey, Entry: siteOf(target)}, true
}

// Read reads the document, page or folder at address.
func (s *SharePoint) Read(ctx context.Context, address string) (Doc, error) {
	if _, err := parseSPAddress(address); err != nil {
		return Doc{}, err
	}
	address = strings.TrimSpace(address)
	if s == nil || s.Connection == nil {
		return Doc{}, errors.New("SharePoint isn't connected yet. Add the connection with the Microsoft Entra app's tenant ID, client ID and client secret, then try again.")
	}
	conn, err := s.Connection(ctx)
	if err != nil {
		return Doc{}, err
	}
	if err := s.Within(conn, address); err != nil {
		return Doc{}, err
	}
	if conn.Secrets["client_secret"] == "" || conn.Options["client_id"] == "" || conn.Options["tenant"] == "" {
		return Doc{}, errors.New("The connection is missing the Microsoft Entra app's tenant ID, client ID or client secret. Add what is missing, then try again.")
	}
	ctx = withSPConn(ctx, conn)
	var item spItem
	if err := s.getJSON(ctx, "/shares/"+shareID(address)+"/driveItem?$select=name,eTag,webUrl,file,folder,@microsoft.graph.downloadUrl", &item); err != nil {
		return Doc{}, err
	}
	title := strings.TrimSuffix(item.Name, path.Ext(item.Name))
	switch {
	case item.Folder != nil:
		return s.readFolder(ctx, address, title)
	case item.File != nil:
		text, pageTitle, err := s.readFile(ctx, address, item)
		if err != nil {
			return Doc{}, err
		}
		if pageTitle != "" {
			title = pageTitle
		}
		return Doc{Title: title, Text: text, Version: item.ETag}, nil
	}
	return Doc{}, errors.New("That address isn't a document, page or folder Mergepace can read. Give the address of a Word file, a page or a folder.")
}

type spItem struct {
	Name   string `json:"name"`
	ETag   string `json:"eTag"`
	WebURL string `json:"webUrl"`
	// DownloadURL is a short-lived address that needs no sign-in.
	DownloadURL string          `json:"@microsoft.graph.downloadUrl"`
	File        json.RawMessage `json:"file"`
	Folder      json.RawMessage `json:"folder"`
}

type spChildren struct {
	Value []spItem `json:"value"`
}

// readFolder reads the files in a folder (the first MaxFolderDocs of them)
// as one document, a heading for each file.
func (s *SharePoint) readFolder(ctx context.Context, address, title string) (Doc, error) {
	var kids spChildren
	if err := s.getJSON(ctx, "/shares/"+shareID(address)+"/driveItem/children?$select=name,eTag,webUrl,file,@microsoft.graph.downloadUrl&$top=200", &kids); err != nil {
		return Doc{}, err
	}
	var files []spItem
	for _, k := range kids.Value {
		if k.File != nil && readable(k.Name) && k.WebURL != "" {
			files = append(files, k)
		}
	}
	files, note := CapFolder(files)
	var out strings.Builder
	var versions []string
	for _, f := range files {
		text, _, err := s.readFile(ctx, f.WebURL, f)
		if err != nil {
			return Doc{}, err
		}
		out.WriteString("## " + f.Name + "\n\n" + strings.TrimSpace(text) + "\n\n")
		versions = append(versions, f.Name+"\x00"+f.ETag)
	}
	if note != "" {
		out.WriteString(note + "\n")
	}
	if len(files) == 0 {
		return Doc{}, errors.New("That folder has no Word files, text files or pages Mergepace can read.")
	}
	return Doc{Title: title, Text: strings.TrimSpace(out.String()), Version: VersionOf(strings.Join(versions, "\n"))}, nil
}

// FolderDoc is whether name can be one of the files of the folder at an
// address: a file Read has a reading for. The address alone doesn't say
// whether it is a folder's.
func (*SharePoint) FolderDoc(_, name string) bool {
	return !strings.Contains(name, "/") && readable(name)
}

// readable is whether Read has a reading for a file of this name.
func readable(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".docx", ".aspx", ".md", ".markdown", ".txt":
		return true
	}
	return false
}

// readFile reads one file by its address: a Word file, a page, or text.
func (s *SharePoint) readFile(ctx context.Context, address string, it spItem) (text, title string, err error) {
	switch strings.ToLower(path.Ext(it.Name)) {
	case ".aspx":
		return s.readPage(ctx, address)
	case ".docx":
		data, err := s.download(ctx, it.DownloadURL)
		if err != nil {
			return "", "", err
		}
		text, err = docxText(data)
		return text, "", err
	case ".md", ".markdown", ".txt":
		data, err := s.download(ctx, it.DownloadURL)
		if err != nil {
			return "", "", err
		}
		if !utf8.Valid(data) {
			return "", "", ErrNotText
		}
		return strings.TrimSpace(string(data)), "", nil
	}
	return "", "", errors.New("Mergepace reads Word files (.docx), pages (.aspx) and text files (.md, .txt) in SharePoint and OneDrive. Give the address of one of those or of a folder of them.")
}

// download fetches a file's bytes from the short-lived address Graph gave
// for it, which is read without the sign-in token. The scope check places it
// on the site its address is on.
func (s *SharePoint) download(ctx context.Context, address string) ([]byte, error) {
	if u, err := url.Parse(address); err != nil || u.Scheme != "https" || address == "" {
		return nil, errors.New("SharePoint gave no secure address to download the file from. Check that the Entra app may read it.")
	}
	resp, err := s.get(ctx, address, false)
	if err != nil {
		return nil, err
	}
	if err := spStatus(resp.Status); err != nil {
		return nil, err
	}
	// A client that reads less than a Word file can be is cut short without
	// a sign; a file that fills it whole is refused, not read half.
	limit := s.client().MaxBody
	if limit <= 0 {
		limit = integration.DefaultMaxBody
	}
	if limit < sharePointBody && int64(len(resp.Body)) >= limit {
		return nil, errors.New("That file is bigger than Mergepace reads here. Use a smaller file, or ask whoever runs this Mergepace server to allow files up to 8 MB.")
	}
	return resp.Body, nil
}

// Test signs in once for each of the connection's sites (at most 10), for
// the connection's own test. It reads no document.
func (s *SharePoint) Test(ctx context.Context, conn integration.Connection) (string, error) {
	if conn.Secrets["client_secret"] == "" || conn.Options["client_id"] == "" || conn.Options["tenant"] == "" {
		return "", errors.New("The connection is missing the Microsoft Entra app's tenant ID, client ID or client secret. Add what is missing, then test again.")
	}
	var sites []string
	for _, e := range strings.Split(conn.Scope[sitesKey], "\n") {
		if e = strings.Trim(strings.TrimSpace(e), "/"); e != "" {
			sites = append(sites, e)
		}
	}
	if len(sites) == 0 {
		return "", errors.New("The connection lists no sites. Add the sites Mergepace may read, like contoso.sharepoint.com/sites/handbook.")
	}
	sites = sites[:min(len(sites), 10)]
	ctx = withSPConn(ctx, conn)
	for _, site := range sites {
		// A fresh sign-in each time, so each site is checked against the scope.
		s.mu.Lock()
		s.token = ""
		s.mu.Unlock()
		if _, err := s.accessToken(ctx, strings.ToLower(site)); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("Signed in to Microsoft for %d of the connection's sites. Add a document to check that the app may read it.", len(sites)), nil
}

// readPage reads a SharePoint page's text parts as Markdown.
func (s *SharePoint) readPage(ctx context.Context, address string) (text, title string, err error) {
	var li struct {
		Fields struct {
			Title  string `json:"Title"`
			Canvas string `json:"CanvasContent1"`
		} `json:"fields"`
	}
	if err := s.getJSON(ctx, "/shares/"+shareID(address)+"/listItem?$expand=fields($select=Title,CanvasContent1)", &li); err != nil {
		return "", "", err
	}
	var canvas any
	if err := json.Unmarshal([]byte(li.Fields.Canvas), &canvas); err != nil {
		return "", "", errors.New("That page has no text Mergepace can read.")
	}
	var parts []string
	collectHTML(canvas, &parts)
	var out []string
	for _, p := range parts {
		if _, t := HTMLToText(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n\n"), strings.TrimSpace(li.Fields.Title), nil
}

// collectHTML gathers the "innerHTML" of a page's text parts in order
// (objects by their sorted keys, so the same page reads the same).
func collectHTML(v any, out *[]string) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			collectHTML(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if str, ok := x[k].(string); ok {
				if k == "innerHTML" {
					*out = append(*out, str)
				}
				continue
			}
			collectHTML(x[k], out)
		}
	}
}

// getJSON calls Graph (a path from its root, with its query) and reads the
// answer into v.
func (s *SharePoint) getJSON(ctx context.Context, p string, v any) error {
	resp, err := s.get(ctx, s.graph()+p, true)
	if err != nil {
		return err
	}
	if err := spStatus(resp.Status); err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return errors.New("SharePoint answered with something Mergepace can't read. Try again later.")
	}
	return nil
}

// get makes one read; with auth it sends the sign-in token.
func (s *SharePoint) get(ctx context.Context, address string, auth bool) (*integration.Response, error) {
	req := integration.Request{URL: address, Header: http.Header{}}
	if auth {
		reach, _ := spReaches(integration.Request{URL: address})
		tok, err := s.accessToken(ctx, reach.Entry)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return s.client().Do(ctx, req)
}

// spStatus turns a status into plain words; nil for a good one.
func spStatus(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized:
		return errors.New("Microsoft didn't accept the connection's sign-in. Check the tenant ID, client ID and client secret, and that the secret hasn't expired.")
	case status == http.StatusForbidden:
		return errors.New("The Microsoft Entra app may not read that. Give it read access (Sites.Selected, or Files.Read) to the site or item.")
	case status == http.StatusNotFound:
		return errors.New("SharePoint can't find that address. Check it, and that the Entra app can read it.")
	}
	return fmt.Errorf("SharePoint answered with status %d. Try again later.", status)
}

// accessToken signs in as the Entra app (client credentials) and keeps the
// short-lived token in memory until it expires.
func (s *SharePoint) accessToken(ctx context.Context, site string) (string, error) {
	conn, _ := ctx.Value(spConnKey{}).(integration.Connection)
	who := conn.Options["tenant"] + "\x00" + conn.Options["client_id"] + "\x00" + VersionOf(conn.Secrets["client_secret"])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.tokenFor == who && s.now().Before(s.until) {
		return s.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {conn.Options["client_id"]},
		"client_secret": {conn.Secrets["client_secret"]},
		"scope":         {"https://graph.microsoft.com/.default"},
	}
	resp, err := s.client().Do(ctx, integration.Request{
		Method: http.MethodPost, URL: s.login() + "/" + url.PathEscape(conn.Options["tenant"]) + "/oauth2/v2.0/token",
		Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, siteHeader: {site}},
		Body:   []byte(form.Encode()), Idempotent: true,
	})
	if err != nil {
		return "", err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return "", errors.New("Microsoft didn't accept the connection's sign-in. Check the tenant ID, client ID and client secret, and that the secret hasn't expired.")
	}
	var tok struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if json.Unmarshal(resp.Body, &tok) != nil || tok.Token == "" {
		return "", errors.New("Microsoft's sign-in answered with something Mergepace can't read. Try again later.")
	}
	// Renew a minute early.
	s.token, s.tokenFor, s.until = tok.Token, who, s.now().Add(time.Duration(tok.Expires)*time.Second-time.Minute)
	return s.token, nil
}

// CheckNotification reads a Microsoft Graph change notification that came
// in through the signed intake: it refuses one whose client state isn't the
// connection's, and returns what changed (each resource, as Graph names it).
func CheckNotification(body []byte, clientState string) ([]string, error) {
	var n struct {
		Value []struct {
			ClientState string `json:"clientState"`
			Resource    string `json:"resource"`
		} `json:"value"`
	}
	if err := json.Unmarshal(body, &n); err != nil || len(n.Value) == 0 {
		return nil, errors.New("That isn't a change notification from Microsoft.")
	}
	var out []string
	for _, v := range n.Value {
		if !sign.TokenEqual([]byte(clientState), []byte(v.ClientState)) {
			return nil, errors.New("That change notification isn't from this connection: its client state is wrong, so it was ignored.")
		}
		out = append(out, v.Resource)
	}
	return out, nil
}

// ---- Word files ----

var errDocx = errors.New("Mergepace couldn't read that Word file. Check that it opens in Word and is under 8 MB.")

// docxText reads a Word file's body as Markdown: headings, list items and
// tables are kept; images, text boxes, comments and deleted text are not.
func docxText(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", errDocx
	}
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", errDocx
		}
		defer rc.Close()
		return docXML(io.LimitReader(rc, maxXMLBytes))
	}
	return "", errDocx
}

type docTable struct {
	rows [][]string
	row  []string
	cell []string
}

func docXML(r io.Reader) (string, error) {
	d := xml.NewDecoder(r)
	var (
		blocks  []string
		lastLst bool
		para    strings.Builder
		style   string
		list    bool
		ilvl    int
		tables  []*docTable
		skip    int // depth inside a drawing, which holds images and text boxes
		inText  bool
	)
	emit := func(s string, isList bool) {
		sep := "\n\n"
		switch {
		case len(blocks) == 0:
			sep = ""
		case isList && lastLst:
			sep = "\n"
		}
		blocks = append(blocks, sep+s)
		lastLst = isList
	}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errDocx
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if skip > 0 {
				skip++
				continue
			}
			switch t.Name.Local {
			case "drawing", "pict", "object":
				skip = 1
			case "p":
				para.Reset()
				style, list, ilvl = "", false, 0
			case "pStyle":
				style = strings.ToLower(attr(t, "val"))
			case "numPr":
				list = true
			case "numId":
				// numId 0 means "no list" in Word.
				if attr(t, "val") == "0" {
					list = false
				}
			case "ilvl":
				fmt.Sscanf(attr(t, "val"), "%d", &ilvl)
			case "t":
				inText = true
			case "tab":
				para.WriteString(" ")
			case "br", "cr":
				para.WriteString(" ")
			case "tbl":
				tables = append(tables, &docTable{})
			case "tr":
				if n := len(tables); n > 0 {
					tables[n-1].row = nil
				}
			case "tc":
				if n := len(tables); n > 0 {
					tables[n-1].cell = nil
				}
			}
		case xml.CharData:
			if inText && skip == 0 {
				para.Write(t)
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				text := strings.Join(strings.Fields(para.String()), " ")
				if text == "" {
					continue
				}
				if n := len(tables); n > 0 {
					tables[n-1].cell = append(tables[n-1].cell, text)
					continue
				}
				switch {
				case strings.HasPrefix(style, "heading") || style == "title":
					level := 1
					fmt.Sscanf(strings.TrimPrefix(style, "heading"), "%d", &level)
					level = min(max(level, 1), 6)
					emit(strings.Repeat("#", level)+" "+text, false)
				case list:
					emit(strings.Repeat("  ", min(max(ilvl, 0), 6))+"- "+text, true)
				default:
					emit(text, false)
				}
			case "tc":
				if n := len(tables); n > 0 {
					tb := tables[n-1]
					tb.row = append(tb.row, strings.Join(tb.cell, " "))
				}
			case "tr":
				if n := len(tables); n > 0 {
					tb := tables[n-1]
					tb.rows = append(tb.rows, tb.row)
				}
			case "tbl":
				n := len(tables)
				if n == 0 {
					continue
				}
				tb := tables[n-1]
				tables = tables[:n-1]
				if n > 1 { // a table in a cell: its text joins the cell
					outer := tables[n-2]
					for _, row := range tb.rows {
						outer.cell = append(outer.cell, strings.Join(row, " "))
					}
					continue
				}
				if md := markdownTable(tb.rows); md != "" {
					emit(md, false)
				}
			}
		}
	}
	return strings.Join(blocks, ""), nil
}

func attr(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// markdownTable writes rows as a Markdown table, the first row as the header.
func markdownTable(rows [][]string) string {
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	if width == 0 {
		return ""
	}
	line := func(r []string) string {
		cells := make([]string, width)
		for i := range cells {
			if i < len(r) {
				cells[i] = strings.ReplaceAll(r[i], "|", `\|`)
			}
		}
		return "| " + strings.Join(cells, " | ") + " |"
	}
	var out []string
	for i, r := range rows {
		out = append(out, line(r))
		if i == 0 {
			sep := make([]string, width)
			for j := range sep {
				sep[j] = "---"
			}
			out = append(out, "| "+strings.Join(sep, " | ")+" |")
		}
	}
	return strings.Join(out, "\n")
}
