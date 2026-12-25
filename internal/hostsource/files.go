package hostsource

import (
	"context"
	"errors"
	"strings"
)

// Ident is the repository's host (its config ID) and its stable ID there, as
// its group was connected: the host isn't asked. Settings, keys and launchers
// are kept for it, never for the name.
func (r *Repo) Ident(ctx context.Context) (host, id string, err error) {
	if _, ok := r.s.Hosts[r.host]; !ok {
		return "", "", errNotListed
	}
	f, err := r.s.find(ctx, r.host, r.path)
	if err != nil {
		return "", "", err
	}
	return r.host, f.RepoID, nil
}

// Owner is Ident, with the ID there of who the repository belongs to: the
// organization's rules are found by it.
func (r *Repo) Owner(ctx context.Context) (host, owner, id string, err error) {
	if host, id, err = r.Ident(ctx); err != nil {
		return "", "", "", err
	}
	f, err := r.s.find(ctx, r.host, r.path)
	if err == nil && f.OwnerID == "" {
		err = errNoOwner
	}
	return host, f.OwnerID, id, err
}

var errNoOwner = errors.New("the repository's connection doesn't say whose it is")

// DefaultHead is the default branch and the commit at its tip.
func (r *Repo) DefaultHead(ctx context.Context, owner, name string) (branch, head string, err error) {
	if branch, err = r.DefaultBranch(ctx, owner, name); err != nil {
		return "", "", err
	}
	if branch == "" {
		return "", "", errors.New("This repository has no default branch yet. Push a first commit.")
	}
	head, err = r.BranchHead(ctx, owner, name, branch)
	return branch, head, err
}

// MainFiles reads files of the main host's repositories (its client).
type MainFiles interface {
	DefaultHead(ctx context.Context, owner, name string) (branch, head string, err error)
	ReadFile(ctx context.Context, owner, name, ref, path string) (body []byte, found bool, err error)
	DirList(ctx context.Context, owner, name, ref, dir string) (files, dirs []string, found bool, err error)
}

// Files reads each repository's files from its own host: a connected one
// through Sources, any other through Main.
type Files struct {
	Main    MainFiles
	Sources *Sources
}

// DefaultHead is the repository's default branch and the commit at its tip.
func (f Files) DefaultHead(ctx context.Context, owner, name string) (branch, head string, err error) {
	if r := f.Sources.Of(owner + "/" + name); r != nil {
		return r.DefaultHead(ctx, owner, name)
	}
	return f.Main.DefaultHead(ctx, owner, name)
}

// ReadFile reads path at ref; found is false when there is no such file.
func (f Files) ReadFile(ctx context.Context, owner, name, ref, path string) (body []byte, found bool, err error) {
	if r := f.Sources.Of(owner + "/" + name); r != nil {
		return r.ReadFile(ctx, owner, name, ref, path)
	}
	return f.Main.ReadFile(ctx, owner, name, ref, path)
}

// DirList lists the names of the files and folders right inside dir at ref;
// found is false when there is no such folder.
func (f Files) DirList(ctx context.Context, owner, name, ref, dir string) (files, dirs []string, found bool, err error) {
	r := f.Sources.Of(owner + "/" + name)
	if r == nil {
		return f.Main.DirList(ctx, owner, name, ref, dir)
	}
	paths, complete, err := r.TreePaths(ctx, owner, name, ref)
	if err != nil {
		return nil, nil, false, err
	}
	if !complete {
		return nil, nil, false, errors.New("This repository has too many files to list one folder.")
	}
	files, dirs = inside(paths, strings.Trim(dir, "/"))
	return files, dirs, len(files)+len(dirs) > 0, nil
}

// inside is what is right inside dir of a tree's paths, which name the files
// and the folders alike: a folder is one that has something in it.
func inside(paths []string, dir string) (files, dirs []string) {
	folder := map[string]bool{}
	for _, p := range paths {
		if i := strings.LastIndex(p, "/"); i > 0 {
			folder[p[:i]] = true
		}
	}
	for _, p := range paths {
		name, ok := p, dir == ""
		if !ok {
			name, ok = strings.CutPrefix(p, dir+"/")
		}
		switch {
		case !ok || strings.Contains(name, "/"):
		case folder[p]:
			dirs = append(dirs, name)
		default:
			files = append(files, name)
		}
	}
	return files, dirs
}
