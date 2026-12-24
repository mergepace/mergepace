package bitbucket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

var (
	_ codehost.TreeReader = (*Adapter)(nil)
	_ codehost.FileReader = (*Adapter)(nil)
)

const (
	// treePageLen is how many entries one page of a tree asks for (the most
	// Bitbucket gives).
	treePageLen = 100
	// treeDepth is how deep one tree read lists; a folder at that depth may
	// hold more, so the list is then not complete.
	treeDepth = 12
	// maxTreeEntries is the most entries one tree read lists: each page is a
	// call, so it is far below codehost.MaxTreeEntries.
	maxTreeEntries = 5000
	// maxTreePages bounds one tree read: enough pages for maxTreeEntries,
	// with room for folders that hold nothing.
	maxTreePages = maxTreeEntries/treePageLen + 2
)

// treeRepo checks owner (the workspace) and name (the repository's slug)
// before they reach an address.
func treeRepo(owner, name string) ([]string, error) {
	if _, _, ok := split(owner + "/" + name); !ok || !slug.MatchString(owner) || !slug.MatchString(name) {
		return nil, codehost.ErrNotFound
	}
	return []string{"repositories", owner, name}, nil
}

// DefaultBranch is the repository's main branch.
func (a *Adapter) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	base, err := treeRepo(owner, name)
	if err != nil {
		return "", err
	}
	var r repoJSON
	if err := a.get(ctx, a.url(base...), &r); err != nil {
		return "", err
	}
	if r.MainBranch == nil || !branchName.MatchString(r.MainBranch.Name) {
		return "", errUnreadable
	}
	return r.MainBranch.Name, nil
}

// BranchHead is the commit at the tip of branch, in full.
func (a *Adapter) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	base, err := treeRepo(owner, name)
	if err != nil {
		return "", err
	}
	if !branchName.MatchString(branch) || strings.Contains(branch, "..") {
		return "", codehost.ErrNotFound
	}
	segs := append(append(base, "refs", "branches"), strings.Split(branch, "/")...)
	var b struct {
		Target struct {
			Hash string `json:"hash"`
		} `json:"target"`
	}
	if err := a.get(ctx, a.url(segs...), &b); err != nil {
		return "", err
	}
	if !fullSHA.MatchString(b.Target.Hash) {
		return "", errUnreadable
	}
	return b.Target.Hash, nil
}

// TreePaths lists the files and folders at commit. It reads at most
// maxTreeEntries entries and maxTreePages pages, and is not
// complete when there were more, or when a folder at treeDepth may hold
// more than was listed.
func (a *Adapter) TreePaths(ctx context.Context, owner, name, commit string) ([]string, bool, error) {
	base, err := treeRepo(owner, name)
	if err != nil {
		return nil, false, err
	}
	if !commitHash.MatchString(commit) {
		return nil, false, codehost.ErrNotFound
	}
	u := withQuery(a.url(append(base, "src", commit)...)+"/", url.Values{
		"max_depth": {strconv.Itoa(treeDepth)}, "pagelen": {strconv.Itoa(treePageLen)},
	})
	first, err := a.request(ctx, u)
	if err != nil {
		return nil, false, err
	}
	start, err := url.Parse(a.api)
	if err != nil {
		return nil, false, errUnreadable
	}
	var paths []string
	complete := true
	req := first
	for page := 0; ; page++ {
		resp, err := a.client.Do(ctx, req)
		if err != nil {
			return nil, false, fail(err)
		}
		if resp.Status < 200 || resp.Status >= 300 {
			return nil, false, errUnreadable
		}
		var body struct {
			Values []struct {
				Path string `json:"path"`
				Type string `json:"type"`
			} `json:"values"`
			Next string `json:"next"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return nil, false, errUnreadable
		}
		for _, e := range body.Values {
			if e.Type != "commit_file" && e.Type != "commit_directory" {
				continue
			}
			p := strings.Trim(e.Path, "/")
			if p == "" {
				continue
			}
			if len(paths) >= maxTreeEntries {
				return paths, false, nil
			}
			if e.Type == "commit_directory" && strings.Count(p, "/")+1 >= treeDepth {
				complete = false
			}
			paths = append(paths, p)
		}
		if body.Next == "" {
			return paths, complete, nil
		}
		if page+1 >= maxTreePages {
			return paths, false, nil
		}
		nu, err := start.Parse(body.Next)
		if err != nil || nu.Scheme != start.Scheme || !strings.EqualFold(nu.Host, start.Host) {
			return nil, false, errUnreadable // never follow a page on another address
		}
		req.URL = nu.String()
	}
}

// ReadFile reads path at ref (a commit or a branch). found is false for a
// file that isn't there; any other failure, an answer cut at the size
// limit included, is an error.
func (a *Adapter) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	base, err := treeRepo(owner, name)
	if err != nil {
		return nil, false, err
	}
	if !commitHash.MatchString(ref) && !(branchName.MatchString(ref) && !strings.Contains(ref, "..")) {
		return nil, false, codehost.ErrNotFound
	}
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, false, codehost.ErrNotFound
		}
	}
	segs := append(append(base, "src"), strings.Split(ref, "/")...)
	r, err := a.request(ctx, a.url(append(segs, parts...)...))
	if err != nil {
		return nil, false, err
	}
	resp, err := a.client.Do(ctx, r)
	if err != nil {
		return nil, false, fail(err)
	}
	switch {
	case resp.Status == http.StatusNotFound:
		return nil, false, nil
	case resp.Status < 200 || resp.Status >= 300:
		return nil, false, errUnreadable
	}
	limit := a.client.MaxBody
	if limit <= 0 {
		limit = integration.DefaultMaxBody
	}
	if int64(len(resp.Body)) >= limit {
		return nil, false, errUnreadable // cut short: never a partial file
	}
	return resp.Body, true, nil
}
