// Package bitbucket is Bitbucket Cloud's adapter for codehost
// (docs/design/hosts, section 1): its client on the shared integrations
// base, repositories and workspaces, an account's role, and the check of
// an incoming webhook's signature. The workspace is the organization.
//
// The readers (changes, their files, pipelines, reviews and notes) are in
// reads.go. Merging answers codehost.ErrUnsupported (see Merge for why),
// and nothing is wired into the server yet.
package bitbucket

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

// Name is the adapter's registered name.
const Name = "bitbucket"

// The addresses Bitbucket Cloud answers on.
const (
	DefaultAPI = "https://api.bitbucket.org/2.0"
	DefaultWeb = "https://bitbucket.org"
)

// maxKnown bounds the repository ID → workspace ID memory.
const maxKnown = 10000

// maxListed is the most one list reads: a busy month of pipelines, for
// replay.
const maxListed = 5000

// Config makes an Adapter.
type Config struct {
	// ID is the host's config ID: the first half of every stored key.
	ID string
	// API is the REST API's address (DefaultAPI when empty); Web is the
	// web pages' (DefaultWeb when empty). Both are configured by the
	// server's operator, never typed into a form.
	API, Web string
	// Client makes every call. When nil, the adapter makes one for a
	// configured host (docs/integrations.md, "Configured hosts").
	Client *integration.Client
	// Token opens the connection's token for one request, sent as a
	// bearer token; nil sends none. Its error is never shown: it may say
	// more than a person should see.
	Token func(ctx context.Context) (string, error)
}

// Adapter is Bitbucket Cloud as a codehost.Host. Make one with New.
type Adapter struct {
	// It can't build a merge train's branch yet: the train stays off here.
	codehost.NoTrain

	id, api, web string
	client       *integration.Client
	token        func(ctx context.Context) (string, error)

	mu        sync.Mutex
	workspace map[string]string // repository UUID → its workspace's UUID, as last read
}

var _ codehost.Host = (*Adapter)(nil)

// New makes an Adapter from cfg.
func New(cfg Config) *Adapter {
	api := strings.TrimRight(cfg.API, "/")
	if api == "" {
		api = DefaultAPI
	}
	web := strings.TrimRight(cfg.Web, "/")
	if web == "" {
		web = DefaultWeb
	}
	c := cfg.Client
	if c == nil {
		c = &integration.Client{Name: Name, Title: "Bitbucket", MaxItems: maxListed, HTTP: &safehttp.Client{ConfiguredHost: true}}
	}
	return &Adapter{id: cfg.ID, api: api, web: web, client: c, token: cfg.Token, workspace: map[string]string{}}
}

// Spec describes Bitbucket Cloud as a code host.
func Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Bitbucket Cloud", Area: integration.AreaCodeHost, Docs: "docs/hosts/bitbucket.md",
		Secrets: []integration.SecretSpec{
			{Key: "token", Label: "Access token", Help: "A workspace or repository access token from Bitbucket, with read access to repositories, pull requests and the workspace's members, write access to repositories so Mergepace can post its merge check, and read and write access to webhooks (Webhooks: Read and write) so it can add its webhook."},
			{Key: "webhook", Label: "Webhook secret", Help: "Mergepace makes it and gives it to each webhook it adds, to check what Bitbucket sends.", Made: true},
		},
	}
}

// Name is the registered name.
func (*Adapter) Name() string { return Name }

// Spec describes the adapter.
func (*Adapter) Spec() integration.Spec { return Spec() }

// Info is Bitbucket's configuration and words.
func (a *Adapter) Info() codehost.Info {
	return codehost.Info{
		ID: a.id, Kind: Name, BaseURL: a.web, Title: "Bitbucket",
		Nouns: codehost.Nouns{Change: "pull request", ChangeShort: "PR", ChangePrefix: "#", Organization: "workspace", CI: "pipelines"},
	}
}

// Caps are what this adapter can do so far: add its own webhooks and check
// what they send (EnsureWebhook, CheckEvent) and report the merge check
// (ReportCheck).
func (*Adapter) Caps() codehost.Caps {
	return codehost.Caps{codehost.CapEvents: true, codehost.CapWebhooks: true, codehost.CapCheck: true}
}

// slug is a workspace's or repository's name in a path. It starts with a
// letter or digit, so "." and ".." never reach the address.
var slug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// split turns "workspace/repo" into its parts; false for anything else.
func split(path string) (ws, repo string, ok bool) {
	ws, repo, ok = strings.Cut(path, "/")
	if !ok || !slug.MatchString(ws) || !slug.MatchString(repo) {
		return "", "", false
	}
	return ws, repo, true
}

// url is the API's address for the path segments, each escaped.
func (a *Adapter) url(segments ...string) string {
	var b strings.Builder
	b.WriteString(a.api)
	for _, s := range segments {
		b.WriteString("/")
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

// errToken is what a caller sees when the token can't be opened.
var errToken = errors.New("Mergepace couldn't open the Bitbucket access token: set it again in the host's settings")

// request is a GET of u with the connection's token.
func (a *Adapter) request(ctx context.Context, u string) (integration.Request, error) {
	r := integration.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}
	if a.token != nil {
		tok, err := a.token(ctx)
		if err != nil || tok == "" {
			return r, errToken
		}
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	return r, nil
}

// get reads u into out.
func (a *Adapter) get(ctx context.Context, u string, out any) error {
	r, err := a.request(ctx, u)
	if err != nil {
		return err
	}
	_, err = a.client.JSON(ctx, r, nil, out)
	return fail(err)
}

// fail maps the answers a caller must tell apart; everything else passes
// through. Something Mergepace can't read looks the same as something
// that isn't there.
func fail(err error) error {
	var ie *integration.Error
	if errors.As(err, &ie) && !ie.RateLimited && (ie.Status == http.StatusNotFound || ie.Status == http.StatusForbidden || ie.Status == http.StatusUnauthorized) {
		return codehost.ErrNotFound
	}
	return err
}

func (a *Adapter) remember(repo, ws string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.workspace[repo]; !ok && len(a.workspace) >= maxKnown {
		for k := range a.workspace { // evict one at random: it is read again when needed
			delete(a.workspace, k)
			break
		}
	}
	a.workspace[repo] = ws
}

// known is the workspace UUID of a repository read before.
func (a *Adapter) known(repo string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ws, ok := a.workspace[repo]
	return ws, ok
}

type workspaceJSON struct {
	UUID string `json:"uuid"`
	Slug string `json:"slug"`
}

type repoJSON struct {
	UUID       string        `json:"uuid"`
	FullName   string        `json:"full_name"`
	IsPrivate  bool          `json:"is_private"`
	Workspace  workspaceJSON `json:"workspace"`
	MainBranch *struct {
		Name string `json:"name"`
	} `json:"mainbranch"`
}

// Repo reads a repository by "workspace/repo". Its ID is the repository's
// UUID and its owner's the workspace's: both survive a rename.
func (a *Adapter) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	ws, name, ok := split(path)
	if !ok {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	var r repoJSON
	if err := a.get(ctx, a.url("repositories", ws, name), &r); err != nil {
		return codehost.Repo{}, err
	}
	if !uuid.MatchString(r.UUID) || !uuid.MatchString(r.Workspace.UUID) {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	a.remember(r.UUID, r.Workspace.UUID)
	return r.repo(a.web, path), nil
}

// repo maps the answer (its UUIDs already checked) to a Repo. path is
// used when the answer's full name isn't one. An answer without is_private
// reads as public: the stricter reading for what may be served to it.
func (r repoJSON) repo(web, path string) codehost.Repo {
	full := path
	if _, _, ok := split(r.FullName); ok {
		full = r.FullName
	}
	vis := codehost.Public
	if r.IsPrivate {
		vis = codehost.Private
	}
	var branch string
	if r.MainBranch != nil {
		branch = r.MainBranch.Name
	}
	return codehost.Repo{
		ID: r.UUID, OwnerID: r.Workspace.UUID, Path: full,
		DefaultBranch: branch, Visibility: vis, WebURL: web + "/" + full,
	}
}

// Owner reads a workspace by its slug. Every workspace is a group: the
// organization its repositories belong to.
func (a *Adapter) Owner(ctx context.Context, path string) (codehost.Owner, error) {
	if !slug.MatchString(path) {
		return codehost.Owner{}, codehost.ErrNotFound
	}
	var w workspaceJSON
	if err := a.get(ctx, a.url("workspaces", path), &w); err != nil {
		return codehost.Owner{}, err
	}
	if !uuid.MatchString(w.UUID) {
		return codehost.Owner{}, codehost.ErrNotFound
	}
	p := path
	if slug.MatchString(w.Slug) {
		p = w.Slug
	}
	return codehost.Owner{ID: w.UUID, Path: p, Kind: codehost.OwnerGroup}, nil
}

// Merge answers codehost.ErrUnsupported and sends nothing, and the adapter
// doesn't claim CapMerge. Mergepace merges only the exact commit its
// decision is about, and Bitbucket Cloud's merge call
// (POST .../pullrequests/{id}/merge) can't be told which commit that is:
// its body takes only a message, a merge strategy and whether to close the
// source branch, so Bitbucket merges whatever the pull request's head is
// when the call arrives. Reading the head first and merging after leaves a
// gap in which a push slips in, which isn't "exactly the commit", so
// Bitbucket's own merge is left to people until Bitbucket can refuse a
// merge whose head has moved (fail closed; #3753).
func (*Adapter) Merge(context.Context, string, int, string) error {
	return codehost.ErrUnsupported
}
