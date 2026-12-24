package gitlab

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// This file adds each repository's project webhook and re-checks it
// (docs/design/hosts, section 1: "It adds one project webhook per
// repository with a secret only Mergepace knows"; "Webhooks are re-checked
// daily and re-added if removed"). Who calls it, when, and where the secret
// is kept sealed is the caller's part.

var _ codehost.Hooker = (*Adapter)(nil)

// minSecret is the shortest secret EnsureWebhook sets on a webhook: 32
// bytes, as hard to guess as a 256-bit key.
const minSecret = 32

// projectHook is the part of a GitLab project webhook EnsureWebhook reads.
// GitLab never shows a hook's token back, so it isn't here.
type projectHook struct {
	ID                     int64  `json:"id"`
	URL                    string `json:"url"`
	PushEvents             bool   `json:"push_events"`
	PushEventsBranchFilter string `json:"push_events_branch_filter"`
	MergeRequestsEvents    bool   `json:"merge_requests_events"`
	PipelineEvents         bool   `json:"pipeline_events"`
	NoteEvents             bool   `json:"note_events"`
	EnableSSLVerification  bool   `json:"enable_ssl_verification"`
}

// complete says whether h sends every event Mergepace reacts to (merge
// requests, pipelines, notes and pushes on every branch) and checks the
// address's certificate.
func (h projectHook) complete() bool {
	return h.PushEvents && h.PushEventsBranchFilter == "" && h.MergeRequestsEvents &&
		h.PipelineEvents && h.NoteEvents && h.EnableSSLVerification
}

// hookBody is what EnsureWebhook sends to add, fix or update a hook. The token is
// in the body only, sent only to the configured server.
type hookBody struct {
	URL                    string `json:"url"`
	Token                  string `json:"token"`
	PushEvents             bool   `json:"push_events"`
	PushEventsBranchFilter string `json:"push_events_branch_filter"`
	MergeRequestsEvents    bool   `json:"merge_requests_events"`
	PipelineEvents         bool   `json:"pipeline_events"`
	NoteEvents             bool   `json:"note_events"`
	EnableSSLVerification  bool   `json:"enable_ssl_verification"`
}

var (
	errHookSecret = errors.New("Mergepace has no usable secret for this repository's webhook, so it added none: connect the group again")
	errHookURL    = errors.New("Mergepace's webhook address must start with https:// and name the server: check the server's public address in its settings")
	errHookLeft   = errors.New("this repository has more webhooks on GitLab than Mergepace can read, so its own may be left there: remove it on GitLab")
	errHookMany   = errors.New("this repository has more webhooks on GitLab than Mergepace can read, so it added none: remove the ones you don't use on GitLab, then connect the group again")
)

// hookError is a refusal from GitLab in plain words. A refusal (401, 403,
// 404) is also codehost.ErrNotFound: a repository that's gone and one the
// connection can't reach look the same, as everywhere in codehost.
type hookError struct {
	msg      string
	notFound bool
}

func (e *hookError) Error() string { return e.msg }

func (e *hookError) Is(target error) bool { return e.notFound && target == codehost.ErrNotFound }

// EnsureWebhook makes sure repoID (a numeric project ID) has one webhook at
// hookURL that sends every event Mergepace reacts to, with secret as its
// token (codehost.Hooker). It lists the project's hooks; a complete one at
// hookURL is left as it is unless replace is true (GitLab never shows a
// token back, so only replace rewrites it): then it is updated in place
// with secret as its token. One at hookURL with an event or the
// certificate check off is fixed, its token set to secret; with none, one
// is added. It never makes a second hook at one address. wrote is true when
// it wrote (added, fixed or replaced a hook), false when there was nothing
// to do.
//
// A secret shorter than 32 bytes or with bytes other than printable ASCII
// (GitLab sends it back in a header), a hookURL that isn't https:// with a
// host, or a repoID that isn't a project ID sends nothing. GitLab refusing
// is an error that says what to do, never a guess that it worked. No error
// holds the secret or the connection's token.
func (a *Adapter) EnsureWebhook(ctx context.Context, repoID, hookURL string, secret []byte, replace bool) (wrote bool, err error) {
	if !numeric(repoID) {
		return false, codehost.ErrNotFound
	}
	if !usableSecret(secret) {
		return false, errHookSecret
	}
	if u, err := url.Parse(hookURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		return false, errHookURL
	}
	project := "/projects/" + repoID
	page, err := list[projectHook](ctx, a, project+"/hooks"+query("per_page", pageSize))
	if err != nil {
		return false, hookFailed("read", err)
	}
	// first is the first hook at hookURL, done the first complete one:
	// replacing rewrites the complete one (the one sending events), fixing
	// rewrites the first.
	var first, done *projectHook
	for i := range page.Items {
		h := &page.Items[i]
		if h.URL != hookURL {
			continue
		}
		if h.complete() {
			if !replace {
				return false, nil
			}
			if done == nil && h.ID > 0 {
				done = h
			}
		}
		if first == nil && h.ID > 0 {
			first = h
		}
	}
	found, step := first, "fix"
	if done != nil {
		found, step = done, "update"
	}
	if found == nil && page.More {
		// The hook may be on a page past the cap: adding one could make
		// a second at the same address.
		return false, errHookMany
	}
	body := hookBody{
		URL: hookURL, Token: string(secret),
		PushEvents: true, MergeRequestsEvents: true, PipelineEvents: true, NoteEvents: true,
		EnableSSLVerification: true,
	}
	if found != nil {
		err = a.call(ctx, http.MethodPut, project+"/hooks/"+strconv.FormatInt(found.ID, 10), body, nil)
		if err != nil {
			return false, hookFailed(step, err)
		}
		return true, nil
	}
	if err := a.call(ctx, http.MethodPost, project+"/hooks", body, nil); err != nil {
		return false, hookFailed("add", err)
	}
	return true, nil
}

// RemoveWebhook takes away every webhook repoID has at hookURL. A repository
// with none there is nothing to do; one it can't read is an error.
func (a *Adapter) RemoveWebhook(ctx context.Context, repoID, hookURL string) error {
	if !numeric(repoID) || hookURL == "" {
		return codehost.ErrNotFound
	}
	hooks := "/projects/" + repoID + "/hooks"
	page, err := list[projectHook](ctx, a, hooks+query("per_page", pageSize))
	if err != nil {
		return hookFailed("read", err)
	}
	for _, h := range page.Items {
		if h.URL != hookURL || h.ID <= 0 {
			continue
		}
		err := a.call(ctx, http.MethodDelete, hooks+"/"+strconv.FormatInt(h.ID, 10), nil, nil)
		var e *integration.Error
		if err != nil && !(errors.As(err, &e) && e.Status == http.StatusNotFound) { // 404: just gone
			return hookFailed("remove", err)
		}
	}
	if page.More {
		return errHookLeft
	}
	return nil
}

// usableSecret says whether secret is long enough and safe to send in a
// header: printable ASCII, no spaces.
func usableSecret(secret []byte) bool {
	if len(secret) < minSecret {
		return false
	}
	for _, b := range secret {
		if b < 0x21 || b > 0x7e {
			return false
		}
	}
	return true
}

// hookFailed says why reading, adding, fixing or updating the webhook failed and what
// to do. GitLab's own message is outside text, so only the status counts;
// any other error (no token, a rate limit, a timeout) holds no secret and
// passes through. A refusal and a repository the connection can't see look
// the same (list maps them alike, as codehost.ErrNotFound does), and both
// need the same fix.
func hookFailed(step string, err error) error {
	if errors.Is(err, errToken) {
		return err
	}
	var e *integration.Error
	refused := errors.Is(err, codehost.ErrNotFound)
	if !refused && errors.As(err, &e) {
		switch e.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			refused = true
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return &hookError{msg: "GitLab wouldn't " + step + " this repository's webhook at Mergepace's address: check that GitLab can reach the server's public address, then connect the group again"}
		}
	}
	if refused {
		return &hookError{notFound: true, msg: "GitLab didn't let Mergepace " + step + " this repository's webhook: the repository is gone, or the connection lacks the api scope or Maintainer on it. Connect the group again with a Maintainer account"}
	}
	return err
}
