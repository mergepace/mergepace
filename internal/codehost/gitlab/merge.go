package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// This file merges a merge request at exactly the commit Mergepace's
// decision is about (docs/design/hosts, section 1). GitLab refuses the merge
// itself when the merge request's head is no longer that commit, so nothing
// pushed after the decision can slip in. The project's own merge method and
// squash settings apply; Mergepace never asks GitLab to merge later.

// mergeBody is what Merge sends: the commit, and auto-merge off under both
// of GitLab's names for it (older servers know only the first).
type mergeBody struct {
	SHA                       string `json:"sha"`
	MergeWhenPipelineSucceeds bool   `json:"merge_when_pipeline_succeeds"`
	AutoMerge                 bool   `json:"auto_merge"`
}

// mergeAnswer is the part of GitLab's answer Merge checks.
type mergeAnswer struct {
	State                     string `json:"state"`
	SHA                       string `json:"sha"`
	MergeWhenPipelineSucceeds bool   `json:"merge_when_pipeline_succeeds"`
	AutoMerge                 bool   `json:"auto_merge"`
}

// fullSHA says whether sha is a whole commit ID (SHA-1 or SHA-256), not a
// short one: only the whole ID names exactly one commit.
func fullSHA(sha string) bool {
	return (len(sha) == 40 || len(sha) == 64) && hexSHA.MatchString(sha)
}

// Merge merges merge request number of repoID (a numeric project ID) at
// exactly sha. It answers codehost.ErrStale when the merge request has new
// commits, codehost.ErrNotFound when it isn't there or can't be read, and
// an error in plain words when GitLab won't merge it as it stands. Only an
// answer that says it merged is nil: anything else, a lost answer
// included, is an error, never a guess that it merged. The call is sent
// once, never again on its own.
func (a *Adapter) Merge(ctx context.Context, repoID string, number int, sha string) error {
	if !numeric(repoID) || number <= 0 {
		return codehost.ErrNotFound
	}
	ref := a.Info().Nouns.ChangeRef(number)
	if !fullSHA(sha) {
		return fmt.Errorf("Mergepace didn't merge %s: it needs the whole commit ID to merge exactly that commit; this is a bug in Mergepace", ref)
	}
	var got mergeAnswer
	err := a.call(ctx, http.MethodPut, "/projects/"+repoID+"/merge_requests/"+strconv.Itoa(number)+"/merge",
		mergeBody{SHA: sha}, &got)
	if err != nil {
		return mergeFailed(ref, err)
	}
	switch {
	case got.State != "merged" && (got.MergeWhenPipelineSucceeds || got.AutoMerge):
		return fmt.Errorf("GitLab set %s to merge later instead of merging it now, so Mergepace can't say it merged: cancel the auto-merge on GitLab and let Mergepace merge it", ref)
	case got.State != "merged":
		return fmt.Errorf("GitLab didn't say %s merged: look at it on GitLab; Mergepace checks it again with the next event", ref)
	case !strings.EqualFold(got.SHA, sha):
		return fmt.Errorf("GitLab merged %s at another commit than the one Mergepace checked: look at it on GitLab", ref)
	}
	return nil
}

// mergeFailed says why GitLab refused a merge. GitLab's own message is
// outside text and may echo what was sent, so only the status counts.
func mergeFailed(ref string, err error) error {
	if errors.Is(err, errToken) {
		return err
	}
	var e *integration.Error
	if !errors.As(err, &e) {
		return err
	}
	refusal := func(why codehost.MergeWhy, format string, args ...any) error {
		return &codehost.MergeRefusal{Why: why, Status: e.Status, Message: fmt.Sprintf(format, args...)}
	}
	switch e.Status {
	case http.StatusConflict: // "SHA does not match HEAD of source branch"
		return codehost.ErrStale
	case http.StatusNotFound:
		return codehost.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return refusal(codehost.MergeNoPermission, "GitLab didn't let Mergepace merge %s: the connection needs the api scope and the right to merge into the target branch; connect the group again with them", ref)
	case http.StatusMethodNotAllowed:
		return refusal(codehost.MergeNotReady, "GitLab won't merge %s yet: it is a draft, closed, has open threads, or still needs approvals or a passing pipeline. Fix that on GitLab; Mergepace checks it again with the next event", ref)
	case http.StatusNotAcceptable:
		return refusal(codehost.MergeOther, "GitLab can't merge %s: it has conflicts with its target branch. Merge the target branch into it or rebase it, and push", ref)
	case http.StatusUnprocessableEntity:
		return refusal(codehost.MergeNotReady, "GitLab can't merge %s as it stands: it may have conflicts, open threads, or need approvals or a passing pipeline. Look at it on GitLab; Mergepace checks it again with the next event", ref)
	}
	// Anything else (a server error, a lost answer, a rate limit) passes
	// through: the client's errors hold no secret, and none says it merged.
	return err
}
