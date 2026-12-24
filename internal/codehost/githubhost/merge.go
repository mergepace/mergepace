package githubhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// Merge merges pull request number at exactly sha, with the first merge
// method the repository allows: the adapter's own, then squash, merge and
// rebase. A method the repository doesn't allow merges nothing, so the next
// is safe to try. A refusal is a *codehost.MergeRefusal; a rate limit or a
// lost answer comes back as it is.
func (a *Adapter) Merge(ctx context.Context, repoID string, number int, sha string) error {
	owner, name, err := a.known(repoID)
	if err != nil {
		return err
	}
	methods := []string{a.method}
	for _, m := range []string{"squash", "merge", "rebase"} {
		if !slices.Contains(methods, m) {
			methods = append(methods, m)
		}
	}
	for _, m := range methods {
		err = a.api.MergePull(ctx, owner, name, number, sha, m)
		if !methodRefused(err) {
			break
		}
	}
	return mergeRefusal(err)
}

// answeredWith says whether err is GitHub answering status with words in
// its body.
func answeredWith(err error, status int, words string) bool {
	var ge *github.Error
	return errors.As(err, &ge) && ge.Status == status && strings.Contains(strings.ToLower(ge.Body), words)
}

// methodRefused says whether GitHub refused only the way of merging
// ("Squash merges are not allowed on this repository").
func methodRefused(err error) bool {
	return answeredWith(err, http.StatusMethodNotAllowed, "not allowed")
}

// limited says whether ge is GitHub's rate limit, which it also answers
// with a 403.
func limited(ge *github.Error) bool {
	b := strings.ToLower(ge.Body)
	return ge.Status == http.StatusTooManyRequests ||
		strings.Contains(b, "rate limit") || strings.Contains(b, "abuse") || strings.Contains(b, "secondary")
}

// mergeRefusal turns GitHub's "no" to a merge into a codehost.MergeRefusal.
// Everything else, nil included, passes through.
func mergeRefusal(err error) error {
	var ge *github.Error
	if !errors.As(err, &ge) || ge.Status < 400 || ge.Status >= 500 || limited(ge) {
		return err
	}
	r := &codehost.MergeRefusal{Why: codehost.MergeOther, Status: ge.Status, Message: answerText(ge)}
	switch {
	case ge.Status == http.StatusForbidden:
		r.Why = codehost.MergeNoPermission
	case answeredWith(err, http.StatusMethodNotAllowed, "base branch was modified"):
		r.Why = codehost.MergeBaseMoved
	case ge.Status == http.StatusMethodNotAllowed && !methodRefused(err):
		r.Why = codehost.MergeNotReady
	case ge.Status == http.StatusConflict:
		r.Err = codehost.ErrStale
	case ge.Status == http.StatusNotFound:
		r.Err = codehost.ErrNotFound
	}
	return r
}

// answerText is GitHub's answer in a refusal: the "message" of a JSON body,
// the body itself, or the status in words.
func answerText(ge *github.Error) string {
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(ge.Body), &body) == nil && body.Message != "" {
		return body.Message
	}
	if strings.TrimSpace(ge.Body) != "" {
		return ge.Body
	}
	return http.StatusText(ge.Status)
}
