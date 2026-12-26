package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Branches and files, for the changes Mergepace opens as a pull request
// for a person to merge (#2993): a branch made from the default branch,
// files written on it, and the pull request (pullcreate.go). Nothing here
// writes to a branch the caller didn't name.

// refPath is the API path of the branch's ref (git/ref/heads/<branch>),
// each part of the branch name escaped on its own so its slashes stay.
func refPath(owner, name, branch string) string {
	var parts []string
	for _, p := range strings.Split(branch, "/") {
		parts = append(parts, url.PathEscape(p))
	}
	return repoPath(owner, name) + "/git/ref/heads/" + strings.Join(parts, "/")
}

// contentsPath is the API path of the file at path.
func contentsPath(owner, name, path string) string {
	var parts []string
	for _, p := range strings.Split(strings.Trim(path, "/"), "/") {
		parts = append(parts, url.PathEscape(p))
	}
	return repoPath(owner, name) + "/contents/" + strings.Join(parts, "/")
}

// BranchRef gives the commit at the head of branch; found is false, with
// no error, when there is no such branch.
func (c *Client) BranchRef(ctx context.Context, owner, name, branch string) (sha string, found bool, err error) {
	var out struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err = c.get(ctx, refPath(owner, name, branch), &out)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if out.Ref != "refs/heads/"+branch || out.Object.SHA == "" {
		// GitHub answers a ref that only starts with the name with a list;
		// that is not this branch.
		return "", false, nil
	}
	return out.Object.SHA, true, nil
}

// CreateBranch makes branch at the commit sha. A branch that already
// exists is a *Error with status 422.
func (c *Client) CreateBranch(ctx context.Context, owner, name, branch, sha string) error {
	body := map[string]string{"ref": "refs/heads/" + branch, "sha": sha}
	return c.send(ctx, http.MethodPost, repoPath(owner, name)+"/git/refs", body, nil)
}

// ResetBranch moves branch to the commit sha, even when that drops commits
// from it (force). Only for a branch Mergepace keeps for its own changes,
// with no open pull request.
func (c *Client) ResetBranch(ctx context.Context, owner, name, branch, sha string) error {
	return c.updateRef(ctx, owner, name, branch, sha, true)
}

// updateRef moves branch to sha (PATCH /git/refs/heads/{branch}); force
// allows dropping commits from it.
func (c *Client) updateRef(ctx context.Context, owner, name, branch, sha string, force bool) error {
	body := map[string]any{"sha": sha, "force": force}
	return c.send(ctx, http.MethodPatch, strings.Replace(refPath(owner, name, branch), "/git/ref/", "/git/refs/", 1), body, nil)
}

// FileAt reads path at ref with the blob ID GitHub needs to replace it
// (PutFile). A missing file is found false, not an error; a directory, a
// link or a file over 256 KB is an error. An answer from the ETag cache is
// one GitHub said is still current, blob ID included.
func (c *Client) FileAt(ctx context.Context, owner, name, ref, path string) (body []byte, sha string, found bool, err error) {
	var out struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Size     int    `json:"size"`
		Content  string `json:"content"`
		SHA      string `json:"sha"`
	}
	err = c.get(ctx, contentsPath(owner, name, path)+"?ref="+url.QueryEscape(ref), &out)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	switch {
	case out.Type != "file":
		return nil, "", false, fmt.Errorf("github: %s in %s/%s is not a file", path, owner, name)
	case out.Size > maxFileBytes:
		return nil, "", false, fmt.Errorf("github: %s in %s/%s is larger than %d KB", path, owner, name, maxFileBytes>>10)
	case out.Encoding != "base64":
		return nil, "", false, fmt.Errorf("github: %s in %s/%s came in an unknown encoding", path, owner, name)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if err != nil {
		return nil, "", false, fmt.Errorf("github: %s in %s/%s: %w", path, owner, name, err)
	}
	return b, out.SHA, true, nil
}

// PutFile writes content to path on branch as one commit with message.
// sha is the blob ID of the file it replaces (FileAt), "" for a new file.
func (c *Client) PutFile(ctx context.Context, owner, name, branch, path, message string, content []byte, sha string) error {
	if branch == "" {
		return errors.New("github: PutFile needs a branch")
	}
	body := map[string]string{
		"message": message,
		"content": base64.StdEncoding.EncodeToString(content),
		"branch":  branch,
	}
	if sha != "" {
		body["sha"] = sha
	}
	return c.send(ctx, http.MethodPut, contentsPath(owner, name, path), body, nil)
}

// DirList lists the files and folders directly in dir ("" for the root)
// at ref, by name: one small read of the contents API, where the
// recursive tree (TreePaths) reads every path of the repository. found is
// false, with no error, when dir doesn't exist or isn't a folder. GitHub
// lists at most 1,000 entries of one folder.
func (c *Client) DirList(ctx context.Context, owner, name, ref, dir string) (files, dirs []string, found bool, err error) {
	var raw json.RawMessage
	err = c.get(ctx, contentsPath(owner, name, dir)+"?ref="+url.QueryEscape(ref), &raw)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '[' {
		return nil, nil, false, nil // a file, a link or a submodule
	}
	var list []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, nil, false, fmt.Errorf("github: listing %s in %s/%s: %w", dir, owner, name, err)
	}
	for _, e := range list {
		switch {
		case e.Name == "":
		case e.Type == "file":
			files = append(files, e.Name)
		case e.Type == "dir":
			dirs = append(dirs, e.Name)
		}
	}
	return files, dirs, true, nil
}
