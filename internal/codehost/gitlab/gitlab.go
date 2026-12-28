// Package gitlab is GitLab as a codehost.Host (docs/design/hosts, section
// 1): a client on the integrations base for a configured GitLab server
// (gitlab.com or a self-managed one), repositories and owners read through
// REST v4, roles mapped from GitLab's access levels, and the check of the
// secret token GitLab sends with each webhook.
//
// The readers for changes, runs, reviews and notes are in reads.go; merging
// a merge request at exactly the decided commit is in merge.go.
package gitlab

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

// Name is the adapter's registered name.
const Name = "gitlab"

// Spec describes the adapter.
func Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "GitLab", Area: integration.AreaCodeHost,
		Docs: "docs/hosts/gitlab.md", HostFolder: ".gitlab",
	}
}

// Config is one configured GitLab server.
type Config struct {
	// ID is the host's config ID: the first half of every stored key.
	ID string
	// BaseURL is the server's web address, e.g. https://gitlab.com. Its
	// API is BaseURL/api/v4. The server's operator lists it; it is never
	// taken from a form or a payload (a configured host, AGENTS.md).
	BaseURL string
	// Token gives the access token for a call: the connection's OAuth
	// token or a group or project access token. It is sent only to
	// BaseURL and never put in an error or a log line.
	Token func(ctx context.Context) (string, error)
	// Anonymous makes every call without a token, for reading a public
	// project from the command line. Token isn't used then.
	Anonymous bool
	// TLS adds to the system's TLS settings, e.g. the root certificate of
	// a self-managed server; nil for the system's.
	TLS *tls.Config
	// Health, when set, records how the server answers.
	Health *integration.Health
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Adapter is GitLab as a codehost.Host. Make one with New.
type Adapter struct {
	// It can't build a merge train's branch yet: the train stays off here.
	codehost.NoTrain

	id    string
	base  string                                    // web address, no closing slash
	api   string                                    // base + "/api/v4"
	token func(ctx context.Context) (string, error) // nil: calls carry none (Config.Anonymous)
	http  *integration.Client
	perms accessCache // what each repository allows, for Setup (permissions.go)
}

var _ codehost.Host = (*Adapter)(nil)

// New makes an adapter for c. The address must be https:// with a host
// and nothing after the path.
func New(c Config) (*Adapter, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the GitLab address must start with https:// and name the server, e.g. https://gitlab.com: check the hosts list in the server's file")
	}
	if c.Token == nil && !c.Anonymous {
		return nil, errors.New("the GitLab host has no connection to call it with: connect a group first")
	}
	a := &Adapter{
		id: c.ID, base: base, api: base + "/api/v4", token: c.Token,
		http: &integration.Client{
			Name: Name, Title: "GitLab", Health: c.Health, Now: c.Now,
			// A configured host: it may be on a private network and use
			// the environment's proxy (docs/integrations.md, "Configured
			// hosts").
			HTTP: &safehttp.Client{TLS: c.TLS, ConfiguredHost: true},
		},
	}
	if c.Anonymous {
		a.token = nil
	}
	a.http.MaxItems = maxFiles // the most one list reads; a change's files are the longest
	return a, nil
}

// Name is the registered name.
func (*Adapter) Name() string { return Name }

// Spec describes the adapter.
func (*Adapter) Spec() integration.Spec { return Spec() }

// Info is the server's configuration and GitLab's words.
func (a *Adapter) Info() codehost.Info {
	return codehost.Info{
		ID: a.id, Kind: Name, BaseURL: a.base, Title: "GitLab",
		RequireCheck: "1. On GitLab, open the project's Settings → Merge requests.\n" +
			"2. Under Merge checks, tick Pipelines must succeed.\n" +
			"3. Press Save changes. Mergepace's check is part of the merge request's pipeline, so GitLab refuses a merge until it passes.",
		Nouns: codehost.Nouns{Change: "merge request", ChangeShort: "MR", ChangePrefix: "!", Organization: "group", CI: "pipelines", UpdateBranch: "Rebase source branch"},
	}
}

// Caps are the optional parts built so far: merging the exact commit,
// reporting the merge check as a commit status and keeping each
// repository's webhook (Hooker, hooks.go). Each is declared once its
// part is built and tested, never before (docs/design/hosts, "never
// claimed until tested").
func (*Adapter) Caps() codehost.Caps {
	return codehost.Caps{codehost.CapMerge: true, codehost.CapCheck: true, codehost.CapWebhooks: true}
}

// errToken is what a call answers when there is no token to send. It says
// nothing of why, so no part of a token can reach it.
var errToken = errors.New("Mergepace has no working GitLab connection for this: connect the group again")

// auth is the headers a call carries: the connection's token, or none when
// the adapter reads anonymously.
func (a *Adapter) auth(ctx context.Context) (http.Header, error) {
	if a.token == nil {
		return http.Header{}, nil
	}
	tok, err := a.token(ctx)
	if err != nil || tok == "" {
		return nil, errToken
	}
	return http.Header{"Authorization": {"Bearer " + tok}}, nil
}

// get reads one API path (already escaped) into out.
func (a *Adapter) get(ctx context.Context, path string, out any) error {
	return a.call(ctx, http.MethodGet, path, nil, out)
}

// call sends in (when not nil) as JSON to one API path (already escaped)
// and reads a 2xx answer into out (when not nil). Only a GET may be sent
// again: a write is sent at most once. Without a token nothing is sent.
func (a *Adapter) call(ctx context.Context, method, path string, in, out any) error {
	return a.callURL(ctx, method, a.api+path, in, out)
}

// callURL is call for a full address on the configured server (one outside
// the API, such as GitLab's OAuth token information).
func (a *Adapter) callURL(ctx context.Context, method, address string, in, out any) error {
	h, err := a.auth(ctx)
	if err != nil {
		return err
	}
	_, err = a.http.JSON(ctx, integration.Request{
		Method: method,
		URL:    address,
		Header: h,
	}, in, out)
	return err
}

// fail maps an answer the caller must tell apart: a repository or owner
// that isn't there and one the connection can't read look the same.
// Everything else passes through (the client's errors hold no secret).
func fail(err error) error {
	var e *integration.Error
	if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusForbidden || e.Status == http.StatusUnauthorized) {
		return codehost.ErrNotFound
	}
	return err
}

// segments splits a namespace or repository path into its parts; false
// for anything that isn't plain "a/b/c" (empty parts, dot parts).
func segments(path string) ([]string, bool) {
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, false
		}
	}
	return parts, true
}

// numeric says whether id is a GitLab numeric ID, so it can't reach
// another API path.
func numeric(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

type namespace struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"` // "group" or "user"
	Path     string `json:"path"`
	FullPath string `json:"full_path"`
	ParentID *int64 `json:"parent_id"`
}

type project struct {
	ID                int64     `json:"id"`
	PathWithNamespace string    `json:"path_with_namespace"`
	DefaultBranch     string    `json:"default_branch"`
	Visibility        string    `json:"visibility"`
	WebURL            string    `json:"web_url"`
	Namespace         namespace `json:"namespace"`
	CreatedAt         time.Time `json:"created_at"`
}

// Repo reads a repository (a GitLab project) by its full path,
// "top/sub/name". Its owner is the top-level namespace: a repository at
// "top/sub/name" belongs to "top".
func (a *Adapter) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	parts, ok := segments(path)
	if !ok || len(parts) < 2 {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	var p project
	if err := a.get(ctx, "/projects/"+url.PathEscape(path), &p); err != nil {
		return codehost.Repo{}, fail(err)
	}
	if p.ID <= 0 {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	var ownerID int64
	if top, _, nested := strings.Cut(p.Namespace.FullPath, "/"); nested || p.Namespace.ID <= 0 {
		if top == "" {
			top = parts[0]
		}
		o, err := a.Owner(ctx, top)
		if err != nil {
			return codehost.Repo{}, err
		}
		ownerID, _ = strconv.ParseInt(o.ID, 10, 64)
	} else {
		ownerID = p.Namespace.ID
	}
	return p.repo(a.base, path, ownerID), nil
}

// repo maps a project the way Repo reads one: owner is the top-level
// namespace's ID, "internal" and anything unknown is public (the stricter
// reading), and the link only ever points to the configured server at
// base. fallbackPath is used when the project didn't say its own path.
func (p project) repo(base, fallbackPath string, ownerID int64) codehost.Repo {
	vis := codehost.Public // "internal" and anything unknown: the stricter reading
	if p.Visibility == "private" {
		vis = codehost.Private
	}
	full := p.PathWithNamespace
	if full == "" {
		full = fallbackPath
	}
	web := p.WebURL
	if !strings.HasPrefix(web, base+"/") {
		web = base + "/" + full // a link only ever to the configured server
	}
	return codehost.Repo{
		ID: strconv.FormatInt(p.ID, 10), OwnerID: strconv.FormatInt(ownerID, 10), Path: full,
		DefaultBranch: p.DefaultBranch, Visibility: vis, WebURL: web, Created: p.CreatedAt,
	}
}

// Owner reads an organization or a person by its top-level path. A
// subgroup isn't an owner (its repositories belong to the top-level
// group), so a nested path, or a namespace with a parent, is ErrNotFound.
func (a *Adapter) Owner(ctx context.Context, path string) (codehost.Owner, error) {
	parts, ok := segments(path)
	if !ok || len(parts) != 1 {
		return codehost.Owner{}, codehost.ErrNotFound
	}
	ns, err := a.namespace(ctx, url.PathEscape(path))
	if err != nil {
		return codehost.Owner{}, err
	}
	kind := codehost.OwnerPerson
	if ns.Kind == "group" {
		kind = codehost.OwnerGroup
	}
	return codehost.Owner{ID: strconv.FormatInt(ns.ID, 10), Path: ns.FullPath, Kind: kind}, nil
}

// namespace reads a top-level namespace by ID or escaped path.
func (a *Adapter) namespace(ctx context.Context, key string) (namespace, error) {
	var ns namespace
	p := "/namespaces/" + key
	if a.token == nil {
		// GitLab lists namespaces only to people signed in. A public group
		// reads under the same ID as its namespace.
		p, ns.Kind = "/groups/"+key+"?with_projects=false", "group"
	}
	if err := a.get(ctx, p, &ns); err != nil {
		return namespace{}, fail(err)
	}
	if ns.ID <= 0 || ns.ParentID != nil || (ns.Kind != "group" && ns.Kind != "user") {
		return namespace{}, codehost.ErrNotFound
	}
	if ns.FullPath == "" {
		ns.FullPath = ns.Path
	}
	return ns, nil
}
