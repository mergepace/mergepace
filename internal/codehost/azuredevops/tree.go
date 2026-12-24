package azuredevops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// The adapter reads a repository's default branch and its files at one
// commit for the shared readers (codehost.Trees and the file reads), which
// keep the answer per commit: nothing here asks on a timer.
var (
	_ codehost.TreeReader = (*Adapter)(nil)
	_ codehost.FileReader = (*Adapter)(nil)
)

const (
	// maxTreeEntries is the most entries one tree read lists: below what one
	// answer's size allows, so the cut is always at the same place.
	maxTreeEntries = 20_000
	// maxTreePages bounds the pages of one tree read, if Azure DevOps
	// answers with a continuation token.
	maxTreePages = 20
	// maxFileBytes bounds ReadFile: the files Mergepace reads are small.
	// A bigger one is an error, never a cut-short body taken for the file.
	maxFileBytes = 256 << 10
)

// errTreeOdd is a tree answer that isn't a list of items.
var errTreeOdd = errors.New("Azure DevOps answered with a file list Mergepace can't read: try again in a minute")

// repoAddress is the address of owner ("organization/project") and name's
// repository, checked before it reaches a path: the organization must be
// this adapter's and every part plain.
func (a *Adapter) repoAddress(owner, name string) (string, error) {
	parts, ok := segments(owner)
	if !ok || len(parts) != 2 || !strings.EqualFold(parts[0], a.org) {
		return "", codehost.ErrNotFound
	}
	if _, ok := segments(name); !ok || strings.Contains(name, "/") {
		return "", codehost.ErrNotFound
	}
	return a.base + "/" + url.PathEscape(parts[1]) + "/_apis/git/repositories/" + url.PathEscape(name), nil
}

// DefaultBranch is the repository's default branch.
func (a *Adapter) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	u, err := a.repoAddress(owner, name)
	if err != nil {
		return "", err
	}
	var r struct {
		DefaultBranch string `json:"defaultBranch"`
	}
	if err := a.get(ctx, u, nil, &r); err != nil {
		return "", fail(err)
	}
	b := branchName(r.DefaultBranch)
	if b == "" {
		return "", codehost.ErrNotFound // an empty repository has none
	}
	return b, nil
}

// BranchHead is the commit at the tip of branch.
func (a *Adapter) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	u, err := a.repoAddress(owner, name)
	if err != nil {
		return "", err
	}
	if _, ok := segments(branch); !ok {
		return "", codehost.ErrNotFound
	}
	var r struct {
		Value []struct {
			Name     string `json:"name"`
			ObjectID string `json:"objectId"`
		} `json:"value"`
	}
	if err := a.get(ctx, u+"/refs", url.Values{"filter": {"heads/" + branch}}, &r); err != nil {
		return "", fail(err)
	}
	// The filter matches by prefix: only the branch itself counts.
	for _, ref := range r.Value {
		if ref.Name == "refs/heads/"+branch {
			if !hexSHA.MatchString(ref.ObjectID) {
				return "", errAnswer
			}
			return strings.ToLower(ref.ObjectID), nil
		}
	}
	return "", codehost.ErrNotFound
}

// version is the query that picks a commit, or a branch when ref isn't a
// commit ID.
func version(ref string) url.Values {
	typ := "branch"
	if hexSHA.MatchString(ref) {
		typ = "commit"
	}
	return url.Values{"versionDescriptor.version": {ref}, "versionDescriptor.versionType": {typ}}
}

type itemJSON struct {
	Path     string `json:"path"`
	IsFolder bool   `json:"isFolder"`
}

// TreePaths lists every path at commit (files and folders). complete is
// false when the list was cut at maxTreeEntries, or Azure DevOps
// answered more than Mergepace reads.
func (a *Adapter) TreePaths(ctx context.Context, owner, name, commit string) ([]string, bool, error) {
	u, err := a.repoAddress(owner, name)
	if err != nil {
		return nil, false, err
	}
	if !hexSHA.MatchString(commit) {
		return nil, false, codehost.ErrNotFound
	}
	q := version(strings.ToLower(commit))
	q.Set("scopePath", "/")
	q.Set("recursionLevel", "Full")
	var paths []string
	token := ""
	for page := 0; page < maxTreePages; page++ {
		if token != "" {
			q.Set("continuationToken", token)
		}
		resp, err := a.send(ctx, http.MethodGet, u+"/items", q, true, nil, nil)
		if err != nil {
			return nil, false, fail(err)
		}
		items, cut, err := a.items(resp.Body)
		if err != nil {
			return nil, false, err
		}
		for _, it := range items {
			p := strings.Trim(it.Path, "/")
			if p == "" {
				continue // the root
			}
			if len(paths) >= maxTreeEntries {
				return paths, false, nil
			}
			paths = append(paths, p)
		}
		if cut {
			return paths, false, nil
		}
		if token = resp.Header.Get(continuationHeader); token == "" {
			return paths, true, nil
		}
	}
	return paths, false, nil
}

// items reads the "value" list of an items answer one item at a time, so a
// list longer than the body Mergepace reads still gives its first items.
// cut is true when the body ran out in the middle of the list; a body that
// was not cut but isn't a list is an error.
func (a *Adapter) items(body []byte) (items []itemJSON, cut bool, err error) {
	limit := a.http.MaxBody
	if limit <= 0 {
		limit = integration.DefaultMaxBody
	}
	full := int64(len(body)) >= limit // the rest of the answer was dropped
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, e := dec.Token(); e != nil || t != json.Delim('{') {
		return nil, false, errTreeOdd
	}
	found := false
	for dec.More() {
		t, e := dec.Token()
		key, _ := t.(string)
		if e != nil {
			break
		}
		if key != "value" {
			var skip json.RawMessage
			if e := dec.Decode(&skip); e != nil {
				break
			}
			continue
		}
		if t, e := dec.Token(); e != nil || t != json.Delim('[') {
			break
		}
		found = true
		for dec.More() {
			var it itemJSON
			if e := dec.Decode(&it); e != nil {
				return items, full, a.cutOrOdd(full)
			}
			items = append(items, it)
		}
		if t, e := dec.Token(); e != nil || t != json.Delim(']') {
			return items, full, a.cutOrOdd(full)
		}
	}
	if !found {
		return nil, false, errTreeOdd
	}
	return items, false, nil
}

// cutOrOdd is the error for a list that stopped early: none when the body
// was cut at the limit (the caller says the list is incomplete).
func (a *Adapter) cutOrOdd(full bool) error {
	if full {
		return nil
	}
	return errTreeOdd
}

// ReadFile reads path at ref (a commit, or a branch). found is false when
// there is no such file. A file bigger than 256 KB, or any other failure,
// is an error.
func (a *Adapter) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	u, err := a.repoAddress(owner, name)
	if err != nil {
		return nil, false, err
	}
	path = strings.TrimLeft(path, "/")
	if _, ok := segments(path); !ok || ref == "" || strings.ContainsFunc(ref, isControl) {
		return nil, false, codehost.ErrNotFound
	}
	q := version(ref)
	q.Set("path", "/"+path)
	q.Set("$format", "octetStream")
	resp, err := a.send(ctx, http.MethodGet, u+"/items", q, true, nil, nil)
	var e *integration.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fail(err)
	}
	if len(resp.Body) > maxFileBytes {
		return nil, false, fmt.Errorf("azuredevops: %s is larger than %d KB: Mergepace doesn't read it", path, maxFileBytes>>10)
	}
	return resp.Body, true, nil
}
