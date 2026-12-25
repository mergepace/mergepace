package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Train branches (docs/design/launch, "Merge train when the code host has
// no queue"): merging a pull request's head into a branch Mergepace made,
// reading a commit's tree to compare two commits, and deleting the branch
// when its train ends. Nothing here writes to a branch the caller didn't
// name.

// ErrMergeConflict is what MergeIntoBranch answers when GitHub can't merge
// the head into the branch without a person (409).
var ErrMergeConflict = errors.New("github: the head conflicts with the branch")

// MergeIntoBranch merges commit head into branch (POST /merges) and returns
// branch's new head. When the branch already has head, GitHub merges
// nothing (204) and the answer is the branch's head as it is. A conflict is
// ErrMergeConflict; a branch or commit GitHub doesn't have is a *Error with
// status 404. It isn't retried.
func (c *Client) MergeIntoBranch(ctx context.Context, owner, name, branch, head, message string) (string, error) {
	in := struct {
		Base    string `json:"base"`
		Head    string `json:"head"`
		Message string `json:"commit_message,omitempty"`
	}{branch, head, message}
	var out struct {
		SHA string `json:"sha"`
	}
	err := c.send(ctx, http.MethodPost, repoPath(owner, name)+"/merges", in, &out)
	var ge *Error
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusConflict:
		return "", ErrMergeConflict
	case errors.Is(err, io.EOF):
		// 204: nothing to merge, the branch already has head.
		sha, found, err := c.BranchRef(ctx, owner, name, branch)
		if err != nil {
			return "", err
		}
		if !found {
			return "", &Error{Status: http.StatusNotFound, Path: refPath(owner, name, branch)}
		}
		return sha, nil
	case err != nil:
		return "", err
	case out.SHA == "":
		return "", errors.New("GitHub merged into " + branch + " without saying which commit it made: try again later")
	}
	return out.SHA, nil
}

// CommitTree reads the tree a commit holds (GET /git/commits/{sha}). For a
// full SHA the answer never changes. An answer without a tree is an error:
// never a guess.
func (c *Client) CommitTree(ctx context.Context, owner, name, sha string) (string, error) {
	var b struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.get(ctx, repoPath(owner, name)+"/git/commits/"+url.PathEscape(sha), &b); err != nil {
		return "", err
	}
	if b.SHA == "" || b.Tree.SHA == "" {
		return "", errors.New("GitHub answered for commit " + sha + " without its tree: try again later")
	}
	return b.Tree.SHA, nil
}

// DeleteBranch deletes branch (DELETE /git/refs/heads/{branch}). A branch
// that is already gone is no error.
func (c *Client) DeleteBranch(ctx context.Context, owner, name, branch string) error {
	err := c.send(ctx, http.MethodDelete, strings.Replace(refPath(owner, name, branch), "/git/ref/", "/git/refs/", 1), nil, nil)
	var ge *Error
	if errors.As(err, &ge) && (ge.Status == http.StatusNotFound ||
		ge.Status == http.StatusUnprocessableEntity && strings.Contains(ge.Body, "Reference does not exist")) {
		return nil
	}
	return err
}

// CreateCommit makes a commit holding tree, with parents, and returns it
// (POST /git/commits). It moves no branch: on its own it starts no CI. An
// answer without the commit's SHA is an error.
func (c *Client) CreateCommit(ctx context.Context, owner, name, tree, message string, parents []string) (string, error) {
	in := struct {
		Message string   `json:"message"`
		Tree    string   `json:"tree"`
		Parents []string `json:"parents"`
	}{message, tree, parents}
	var out struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, repoPath(owner, name)+"/git/commits", in, &out); err != nil {
		return "", err
	}
	if out.SHA == "" {
		return "", errors.New("GitHub made a commit without saying which: try again later")
	}
	return out.SHA, nil
}

// MoveBranch moves branch forward to the commit sha (PATCH
// /git/refs/heads/{branch}), never forced: GitHub refuses (a *Error with
// status 422) when sha doesn't build on the branch's head, so a branch
// someone else moved is never overwritten.
func (c *Client) MoveBranch(ctx context.Context, owner, name, branch, sha string) error {
	body := map[string]any{"sha": sha, "force": false}
	return c.send(ctx, http.MethodPatch, strings.Replace(refPath(owner, name, branch), "/git/ref/", "/git/refs/", 1), body, nil)
}
