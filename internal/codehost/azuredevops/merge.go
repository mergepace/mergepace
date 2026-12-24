package azuredevops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// The refusals Merge tells apart, in plain words that say what to do. None
// holds Azure DevOps's own message, which may quote outside text.
var (
	errPolicy    error = &codehost.MergeRefusal{Why: codehost.MergeNotReady, Message: "Azure DevOps won't complete this pull request: its branch policies aren't met yet (required reviewers, builds or work items). Meet them on Azure DevOps, or complete it by hand"}
	errConflicts error = &codehost.MergeRefusal{Why: codehost.MergeOther, Message: "Azure DevOps can't complete this pull request: it has merge conflicts with its target branch. Resolve them and push, then Mergepace checks it again"}
	errNoMerge   error = &codehost.MergeRefusal{Why: codehost.MergeNoPermission, Message: "Mergepace's Azure DevOps connection may not complete pull requests in this repository: give its account Contribute to pull requests there, or complete it by hand"}
	errNotActive error = &codehost.MergeRefusal{Why: codehost.MergeOther, Message: "Azure DevOps won't complete this pull request: it isn't active any more (completed or abandoned). Mergepace reads it again"}
	errFailed    error = &codehost.MergeRefusal{Why: codehost.MergeOther, Message: "Azure DevOps couldn't complete this pull request: open it on Azure DevOps to see why, or complete it by hand"}
)

// commitID is a commit as Mergepace sends it: SHA-1 or SHA-256 in hex.
var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// completeJSON is the update that completes a pull request. Only these two
// fields are sent: no completionOptions (the repository's merge strategy
// and branch policies apply, none is bypassed) and no autoCompleteSetBy
// (Mergepace never leaves a pull request to complete itself later, at a
// commit it didn't decide on).
type completeJSON struct {
	Status                string     `json:"status"`
	LastMergeSourceCommit commitJSON `json:"lastMergeSourceCommit"`
}

// completedJSON is what the update answers: the pull request, and how its
// asynchronous merge stands.
type completedJSON struct {
	prJSON
	MergeStatus string `json:"mergeStatus"`
}

// errorJSON is Azure DevOps's error answer; only its type is read.
type errorJSON struct {
	TypeKey string `json:"typeKey"`
}

// Merge completes pull request number at exactly sha: the update names sha
// as the source commit, so Azure DevOps refuses it when the source branch
// has moved since (codehost.ErrStale). The repository's branch policies
// and merge strategy apply. Azure DevOps merges asynchronously: Merge
// answers once the completion is accepted, and a later read shows the
// merge. The update is sent once and never again, so a lost answer is an
// error, not a second completion.
func (a *Adapter) Merge(ctx context.Context, repoID string, number int, sha string) error {
	base, err := a.repoURL(repoID)
	if err != nil {
		return err
	}
	if number <= 0 {
		return codehost.ErrNotFound
	}
	sha = strings.ToLower(sha)
	if !commitID.MatchString(sha) {
		return codehost.ErrStale // not a commit, so not the head
	}
	var out completedJSON
	resp, err := a.send(ctx, http.MethodPatch, base+"/pullRequests/"+strconv.Itoa(number), nil, false,
		completeJSON{Status: "completed", LastMergeSourceCommit: commitJSON{CommitID: sha}}, &out)
	if err != nil {
		return refused(resp, err)
	}
	if _, err := a.change(out.prJSON, repoID); err != nil || out.ID != number {
		return errAnswer
	}
	if c := out.LastMergeSourceCommit; c == nil || !strings.EqualFold(c.CommitID, sha) {
		return codehost.ErrStale
	}
	if out.Status != "completed" && out.Status != "active" {
		return errNotActive
	}
	switch out.MergeStatus {
	case "conflicts":
		return errConflicts
	case "rejectedByPolicy":
		return errPolicy
	case "failure":
		return errFailed
	}
	// queued, succeeded, or not set yet: the completion is accepted.
	return nil
}

// refused maps a refused update by its status and Azure DevOps's error
// type. Anything it doesn't know stays an error: never taken for a merge.
func refused(resp *integration.Response, err error) error {
	var e *integration.Error
	if !errors.As(err, &e) || resp == nil {
		return err
	}
	var body errorJSON
	_ = json.Unmarshal(resp.Body, &body)
	kind := strings.ToLower(body.TypeKey)
	switch {
	case strings.Contains(kind, "stale") || e.Status == http.StatusConflict:
		return codehost.ErrStale
	case strings.Contains(kind, "policy"):
		return errPolicy
	case strings.Contains(kind, "conflict"):
		return errConflicts
	case e.Status == http.StatusForbidden:
		return errNoMerge
	}
	return fail(err)
}
