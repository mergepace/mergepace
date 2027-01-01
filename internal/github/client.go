// Package github is a small REST client for the parts of the GitHub API
// Mergepace reads: pull requests, their files, and Actions workflow runs.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
)

// Client talks to the GitHub REST API. Don't copy a Client after first
// use: a copy would share its kept answers and rate-limit state. Pass a
// *Client instead (go vet's copylocks check catches copies, through keptMu).
type Client struct {
	// BaseURL is GitHub's API address; it must be https:// (a call to any
	// other is refused before anything is sent).
	BaseURL string
	Token   string
	// HTTP is for tests only: its Transport (an httptest server's, see
	// internal/codehost/githubhost/githubtest) makes each attempt, and its
	// Timeout bounds one; a retry waits a millisecond, not the base's
	// backoff. Every call still goes through the integrations
	// base's shared client (redirect.go), whatever HTTP holds. Production
	// leaves it nil, so each call uses the base's own transport.
	HTTP *http.Client
	// RepoToken, when set, gives the token for requests about one
	// repository (paths under /repos/{owner}/{name}). A GitHub App uses it to
	// answer with that repository's installation token. Other requests use
	// Token.
	RepoToken func(ctx context.Context, owner, name string) (string, error)
	// Log gets the rate-limit lines and the hourly call counts;
	// slog.Default() when nil.
	Log *slog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// FeedWait is how long one read or write of the RunFeed may take
	// before GitHub is read as without it. Zero means 2 seconds; tests
	// set it long so a busy runner can't end the wait first.
	FeedWait time.Duration
	// Health records how GitHub answers (the one place "is GitHub
	// answering?" is read from: Status); one of its own when nil.
	Health *integration.Health
	// Call, when set, makes every call instead of the shared clients the
	// client builds itself (redirect.go): tests use it to run GitHub
	// through the integrations conformance kit. Its Health is the one
	// Status reads.
	Call *integration.Client

	ownHealth *integration.Health // made on first use when Health is nil (health.go); guarded by st.mu
	st        state               // rate limits, call counts and the ETag cache (limit.go)
	// retryWait is the shared client's first wait before a retry
	// (integration.DefaultRetryWait when 0); tests make it short.
	retryWait time.Duration

	keptMu     sync.Mutex
	kp         *kept      // answers kept between calls (review.go), made on first use
	alertMarks AlertMarks // the alert webhooks for every server copy (alertcount.go), nil without

	feedMu sync.Mutex
	feed   RunFeed              // each repository's runs and jobs from events (KeepRuns), nil without
	feedN  int                  // counts KeepRuns calls, so a fill for an earlier feed isn't noted
	fills  map[string]time.Time // when each repository's runs were last read from GitHub into feed
	pushes map[string]pushNote  // the last push to each repository's branch (NotePush), until its run is kept

	noRunMu        sync.Mutex
	noRuns         NoRunNotes // the apps that make no check runs in each repository (KeepNoRunApps), nil without
	headSuitesOnce sync.Once
	headSuites     *listcache.LRU[string, HeadSuite] // what the last strict CI read of each head found of its empty suites (HeadSuites), bounded

	sharedRd sharedReads // repository and branch head answers shared by callers that ask (ShareRecent, sharedrepo.go)
}

// pushNote is a push to a branch: its new head and when it arrived.
type pushNote struct {
	sha string
	at  time.Time
}

// tokenFor picks the token for a request path.
func (c *Client) tokenFor(ctx context.Context, path string) (string, error) {
	if c.RepoToken == nil {
		return c.Token, nil
	}
	owner, name, isRepo, err := repoOf(path)
	if !isRepo {
		return c.Token, nil
	}
	if err != nil {
		// Never fall back to another token for a repository path.
		return "", err
	}
	return c.RepoToken(ctx, owner, name)
}

// repoOf is the repository a request path is about: isRepo is true for
// paths under /repos/, and err says when such a path names no repository.
func repoOf(path string) (owner, name string, isRepo bool, err error) {
	rest, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return "", "", false, nil
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", true, fmt.Errorf("github: bad repository path %q", path)
	}
	owner, err1 := url.PathUnescape(parts[0])
	name, err2 := url.PathUnescape(strings.SplitN(parts[1], "?", 2)[0])
	if err1 != nil || err2 != nil {
		return "", "", true, fmt.Errorf("github: bad repository path %q", path)
	}
	return owner, name, true, nil
}

// Reads for a signed-in person (#3943). A page's reads of a repository can
// be made with the person's own GitHub token (AsPerson), which has an
// hourly limit of its own, so pages keep loading while the installation's
// limit is low and its budget stays for merges, dispatch and merge checks.
// Only reads (get) under /repos/ use it, and only for a repository the
// installation reaches too; writes, access reads (Permission, Approvers)
// and everything else use the installation's token as before. When the
// person's read fails (refused, not found, their own limit, no answer) the
// installation reads it, so a person's token never changes an answer, only
// whose limit pays for it. Their calls are counted apart (personKey), and
// their answers kept for If-None-Match in memory only, under their key.

// personCtx is the context key of the person reads are made for.
type personCtx struct{}

// person is who reads are made for, with their token. Never log it.
type person struct{ login, token string }

// String keeps the token out of anything that prints the context.
func (person) String() string { return "github.person" }

// AsPerson is ctx with its reads of repositories made with the token of
// the signed-in person login (their own GitHub sign-in), as above. ctx is
// returned unchanged for an empty token or a login GitHub can't have.
func (c *Client) AsPerson(ctx context.Context, login, token string) context.Context {
	if token == "" || !validName(login) {
		return ctx
	}
	return context.WithValue(ctx, personCtx{}, person{login: login, token: token})
}

// asInstallation is ctx with no person: reads that answer who may do what
// are always the installation's, and always fresh (ReadFresh).
func asInstallation(ctx context.Context) context.Context {
	ctx = ReadFresh(ctx)
	if p, _ := ctx.Value(personCtx{}).(person); p.token == "" {
		return ctx
	}
	return context.WithValue(ctx, personCtx{}, person{})
}

// personKeyPrefix starts the keys person reads are counted and limited
// under: "person:<owner>/<login>", lower case, so their calls show apart
// from the owner's installation (HourUse.People) and never use its budget.
const personKeyPrefix = "person:"

// personKey is the key a person's calls on owner's repositories are
// counted under (and their answers kept under). GitHub's limit for a user
// token is per user, so the limit itself is kept under personLimitKey.
func personKey(owner, login string) string {
	return personKeyPrefix + strings.ToLower(owner) + "/" + strings.ToLower(login)
}

// personLimitKey is the key a person's limit, budget and requests in flight
// are kept under: by login only, for every owner (#4244).
func personLimitKey(login string) string {
	return personKeyPrefix + strings.ToLower(login)
}

// isPersonKey is true for the keys above (an installation's never start so).
func isPersonKey(key string) bool { return strings.HasPrefix(key, personKeyPrefix) }

// getAsPerson reads path for out with the person ctx carries, if any (see
// AsPerson). done is false when it read nothing and the installation must
// read it; with done true, err is the answer (nil: read).
func (c *Client) getAsPerson(ctx context.Context, path string, out any) (done bool, err error) {
	p, _ := ctx.Value(personCtx{}).(person)
	if p.token == "" {
		return false, nil
	}
	owner, _, isRepo, err := repoOf(path)
	if !isRepo || err != nil {
		return false, nil
	}
	// Fail closed: only a repository the installation reaches too (an
	// installation token for it, usually kept), so a person's token never
	// opens one Mergepace isn't installed on.
	if _, err := c.tokenFor(ctx, path); err != nil {
		return false, nil
	}
	key, lkey := personKey(owner, p.login), personLimitKey(p.login)
	if err := c.beforePerson(ctx, key, lkey); err != nil {
		return false, nil // their own limit: the installation reads it
	}
	req, err := c.bareRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		c.uncount(ctx, key)
		return true, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	c.st.mu.Lock()
	kept := c.st.cache[key+"\n"+path]
	c.st.mu.Unlock()
	if kept.etag != "" {
		req.Header.Set("If-None-Match", kept.etag)
	}
	release, err := c.acquireKey(ctx, lkey)
	if err != nil {
		c.uncount(ctx, key)
		return true, err
	}
	defer release()
	resp, err := c.roundTrip(ctx, callInfo{count: key, limit: lkey, scope: "person", path: path}, req)
	if err != nil {
		if ctx.Err() != nil {
			return true, err
		}
		return false, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		c.countEndpoint(key, path, resp)
	}
	if resp.StatusCode == http.StatusNotModified && kept.etag != "" {
		_ = c.afterPerson(ctx, key, lkey, resp, nil)
		return json.Unmarshal(kept.body, out) == nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		_ = c.afterPerson(ctx, key, lkey, resp, buf)
		return false, nil
	}
	_ = c.afterPerson(ctx, key, lkey, resp, nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil || json.Unmarshal(body, out) != nil {
		return false, nil
	}
	if answers, evicted := c.keepMem(key, path, resp.Header.Get("ETag"), body); answers != nil {
		// Kept in memory only: the stored answers are the installation's.
		answers.forget(evicted)
	}
	return true, nil
}

// ErrAPIURL is FromEnv's error for a GITHUB_API_URL that isn't https://:
// installation tokens never travel unencrypted.
var ErrAPIURL = errors.New("GITHUB_API_URL must start with https://: give your GitHub Enterprise server's HTTPS address.")

// FromEnv builds a client from GITHUB_TOKEN (or GH_TOKEN) and
// GITHUB_API_URL (defaults to https://api.github.com). A GITHUB_API_URL
// that isn't an https:// address with a host fails with ErrAPIURL.
func FromEnv() (*Client, error) {
	c := NewFromEnv()
	if u, err := url.Parse(c.BaseURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, ErrAPIURL
	}
	return c, nil
}

// NewFromEnv is FromEnv without the check: a client whose GITHUB_API_URL
// isn't https:// still fails closed, at each call, before anything is
// sent. Use FromEnv where the server starts.
func NewFromEnv() *Client {
	base := os.Getenv("GITHUB_API_URL")
	if base == "" {
		base = "https://api.github.com"
	}
	tok := os.Getenv("GITHUB_TOKEN")
	if tok == "" {
		tok = os.Getenv("GH_TOKEN")
	}
	return &Client{
		BaseURL: strings.TrimRight(base, "/"),
		Token:   tok,
	}
}

// Error is a non-2xx response from GitHub.
type Error struct {
	Status int
	Path   string
	Body   string
}

// ErrNotFound is what errors.Is finds in an *Error for a 404 or 410: the
// thing isn't there (or isn't shown to this token), as opposed to a request
// that failed (network, 5xx, rate limit). IssueState uses it so callers can
// tell an issue that doesn't exist from one they couldn't read.
var ErrNotFound = errors.New("github: not found")

// Is makes errors.Is(err, ErrNotFound) true for a 404 or 410.
func (e *Error) Is(target error) bool {
	return target == ErrNotFound && (e.Status == http.StatusNotFound || e.Status == http.StatusGone)
}

// Error says the status and GitHub's own message when its body has one.
// The rest of the body is never put in the text: it can echo a request,
// and the error ends up in logs and on pages (Body keeps it for code).
func (e *Error) Error() string {
	if m := e.Message(); m != "" {
		return fmt.Sprintf("github: %s returned %d: %s", e.Path, e.Status, m)
	}
	return fmt.Sprintf("github: %s returned %d", e.Path, e.Status)
}

// RequestError is a request to GitHub that couldn't be made (its method or
// address can't be written), as opposed to one without a token: nothing
// was sent.
type RequestError struct{ Err error }

func (e *RequestError) Error() string { return "github: couldn't make the request: " + e.Err.Error() }
func (e *RequestError) Unwrap() error { return e.Err }

// newRequest makes the request for path with GitHub's headers, body as its
// JSON body (Content-Type set when not nil) and the token for path. When
// the request can't be made (a *RequestError) or gets no token (the
// token's error), the count before made is taken back: nothing is sent.
// Every call to GitHub builds its request here, so they can't drift.
func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	return c.newRequestVia(ctx, method, path, path, body)
}

// bareRequest is the request for path with GitHub's headers and body as
// its JSON body, and no token yet (a *RequestError when it can't be made).
func (c *Client) bareRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, &RequestError{Err: err}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "mergepace")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// newRequestVia is newRequest with the token (and the count taken back)
// of via, a repository path, rather than of path: for a read outside
// /repos/ that must be made with one repository's token.
func (c *Client) newRequestVia(ctx context.Context, method, path, via string, body io.Reader) (*http.Request, error) {
	req, err := c.bareRequest(ctx, method, path, body)
	if err != nil {
		c.unsent(ctx, via)
		return nil, err
	}
	tok, err := c.tokenFor(ctx, via)
	if err != nil {
		c.unsent(ctx, via)
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

// get fetches path and decodes the JSON body into out. While the
// installation's rate limit is used up it makes no call and returns a
// *RateLimitError at once; a refusal for a rate limit returns one too. A
// read GitHub answered before is asked with If-None-Match, and a 304 is
// answered from the cache. A read for a signed-in person (AsPerson) is
// tried with their token first.
func (c *Client) get(ctx context.Context, path string, out any) error {
	if done, err := c.getAsPerson(ctx, path, out); done {
		return err
	}
	etag, kept := c.cachedFor(ctx, path)
	if strings.HasPrefix(etag, finishedMark) {
		// A finished attempt's jobs never change: no request at all, so
		// not even a used-up limit stops it.
		if err := json.Unmarshal(kept, out); err == nil {
			c.servedFromCache(path)
			c.countKept(ctx, path)
			return nil
		}
		etag, kept = "", nil
	}
	if err := c.before(ctx, path); err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	release, err := c.acquire(ctx, path)
	if err != nil {
		return err
	}
	defer release()
	resp, err := c.roundTrip(ctx, c.infoFor(path), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		c.after(ctx, path, resp, nil)
		c.servedFromCache(path)
		return json.Unmarshal(kept, out)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.failed(ctx, path, path, resp)
	}
	c.after(ctx, path, resp, nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return err
	}
	c.keep(path, resp.Header.Get("ETag"), body)
	return nil
}

// getForRepo is get for a path outside /repos/ that is read with the
// token of the repository owner/name and counts against its limits: with
// a GitHub App, that repository's own installation token, so no token for
// the whole installation is made. Its answers aren't kept for
// If-None-Match.
func (c *Client) getForRepo(ctx context.Context, owner, name, path string, out any) error {
	if !ValidRepo(owner, name) {
		return fmt.Errorf("github: bad repository %q/%q", owner, name)
	}
	via := repoPath(owner, name)
	if err := c.before(ctx, via); err != nil {
		return err
	}
	req, err := c.newRequestVia(ctx, http.MethodGet, path, via, nil)
	if err != nil {
		return err
	}
	release, err := c.acquire(ctx, via)
	if err != nil {
		return err
	}
	defer release()
	resp, err := c.roundTrip(ctx, c.infoFor(via), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.failed(ctx, via, path, resp)
	}
	c.after(ctx, via, resp, nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

var namePart = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// validName reports whether s can be one segment of a GitHub path (an
// owner, a repository name or a login): letters, digits, "_", "." and "-",
// and never "." or "..", which would step out of the path.
func validName(s string) bool {
	return namePart.MatchString(s) && s != "." && s != ".."
}

// ValidRepo reports whether owner/name is a plausible GitHub repository name.
// It refuses "." and ".." so a name can't step out of the /repos/ path.
func ValidRepo(owner, name string) bool {
	return validName(owner) && validName(name)
}

func repoPath(owner, name string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}
