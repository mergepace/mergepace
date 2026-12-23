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

// This file reads a repository's files at one commit (codehost.TreeReader
// and FileReader). The shared codehost.Trees cache is the only caller and
// keeps each answer per commit, so nothing here polls or saves. Every read
// fails closed: what can't be read is an error, never a guess.

var (
	_ codehost.TreeReader = (*Adapter)(nil)
	_ codehost.FileReader = (*Adapter)(nil)
)

// maxTreePages bounds one tree read: enough pages of pageSize entries to
// pass codehost.MaxTreeEntries, plus one to see that there is more.
const maxTreePages = codehost.MaxTreeEntries/100 + 1

// maxFileBytes is the most of one file read (the cap the GitHub reader
// uses); a file at or over it is an error, not a cut-short guess.
const maxFileBytes = 1 << 20

// repoPath is the escaped project path of owner/name, "" when either
// is empty or holds an empty or dot part. The owner may hold subgroups.
func repoPath(owner, name string) (string, bool) {
	if _, ok := segments(owner); !ok {
		return "", false
	}
	if _, ok := segments(name); !ok {
		return "", false
	}
	// A name is one part: a "/" in it would move the project's path.
	for _, r := range name {
		if r == '/' {
			return "", false
		}
	}
	return "/projects/" + url.PathEscape(owner+"/"+name), true
}

// DefaultBranch is the repository's default branch.
func (a *Adapter) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	p, ok := repoPath(owner, name)
	if !ok {
		return "", codehost.ErrNotFound
	}
	var out struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := a.get(ctx, p, &out); err != nil {
		return "", fail(err)
	}
	if out.DefaultBranch == "" {
		return "", errBody
	}
	return out.DefaultBranch, nil
}

// BranchHead is the commit at the tip of branch.
func (a *Adapter) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	p, ok := repoPath(owner, name)
	if !ok || branch == "" {
		return "", codehost.ErrNotFound
	}
	var out struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := a.get(ctx, p+"/repository/branches/"+url.PathEscape(branch), &out); err != nil {
		return "", fail(err)
	}
	if !hexSHA.MatchString(out.Commit.ID) {
		return "", errBody
	}
	return out.Commit.ID, nil
}

// TreePaths lists every path at commit, folders included. complete is
// false when the list was cut at codehost.MaxTreeEntries or the page limit.
func (a *Adapter) TreePaths(ctx context.Context, owner, name, commit string) ([]string, bool, error) {
	p, ok := repoPath(owner, name)
	if !ok || !hexSHA.MatchString(commit) {
		return nil, false, codehost.ErrNotFound
	}
	h, err := a.auth(ctx)
	if err != nil {
		return nil, false, err
	}
	var paths []string
	page := "1"
	for n := 0; n < maxTreePages; n++ {
		var entries []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		resp, err := a.http.JSON(ctx, integration.Request{
			Method: http.MethodGet,
			URL:    a.api + p + "/repository/tree" + query("recursive", "true", "ref", commit, "per_page", pageSize, "page", page),
			Header: h,
		}, nil, &entries)
		if err != nil {
			return nil, false, fail(err)
		}
		for _, e := range entries {
			if e.Path == "" {
				continue
			}
			if len(paths) >= codehost.MaxTreeEntries {
				return paths, false, nil
			}
			paths = append(paths, e.Path)
		}
		page = resp.Header.Get("X-Next-Page")
		if page == "" {
			return paths, true, nil
		}
		if v, err := strconv.Atoi(page); err != nil || v < 2 {
			return nil, false, errBody
		}
	}
	return paths, false, nil
}

// ReadFile reads path at ref; found is false for a file that isn't there.
func (a *Adapter) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	p, ok := repoPath(owner, name)
	if !ok || ref == "" {
		return nil, false, codehost.ErrNotFound
	}
	if _, ok := segments(path); !ok {
		return nil, false, codehost.ErrNotFound
	}
	h, err := a.auth(ctx)
	if err != nil {
		return nil, false, err
	}
	h.Set("Accept", "*/*")
	resp, err := a.http.JSON(ctx, integration.Request{
		Method: http.MethodGet,
		URL:    a.api + p + "/repository/files/" + url.PathEscape(path) + "/raw" + query("ref", ref),
		Header: h,
	}, nil, nil)
	if err != nil {
		var e *integration.Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return nil, false, nil
		}
		return nil, false, fail(err)
	}
	limit := int64(maxFileBytes)
	if a.http.MaxBody > 0 && a.http.MaxBody < limit {
		limit = a.http.MaxBody
	}
	if int64(len(resp.Body)) >= limit {
		return nil, false, errors.New("that file is too large for Mergepace to read")
	}
	return resp.Body, true, nil
}
