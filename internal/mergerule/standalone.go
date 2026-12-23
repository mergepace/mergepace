package mergerule

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Folders whose new files stand alone (merging.standalone_folders, #498).
// Two pull requests that change one folder never merge on the same tests
// (the fresh-base rule, internal/web/freshbase.go). In a folder of files
// that don't depend on each other, one release note a file for example, a
// file a pull request only adds can't clash with another added there, so it
// counts for no folder. None by default; more folders is looser. Anything
// unsure counts as before (fail closed): a changed, renamed or removed file,
// a file further down, one that can't be told to be new, and every file when
// the list can't be read.

// MaxStandaloneFolders is how many folders the list takes.
const MaxStandaloneFolders = 20

// StandaloneFoldersError says in plain words what is wrong with folders as
// the list, or nil when it can be used: folders written from the
// repository's top, without wildcards, none twice.
func StandaloneFoldersError(folders []string) error {
	if len(folders) > MaxStandaloneFolders {
		return fmt.Errorf("at most %d folders can be listed. Remove some, then save", MaxStandaloneFolders)
	}
	for i, f := range folders {
		switch {
		case f == "" || f == ".":
			return fmt.Errorf("the repository's top folder can't be listed: a file there counts for every folder. Write a folder, such as docs/changes")
		case len(f) > MaxPattern || badText(f) || strings.Contains(f, ",") || strings.TrimSpace(f) != f:
			return fmt.Errorf("%q can't be a folder: write one folder on each line, at most %d characters, without commas", f, MaxPattern)
		case hasMeta(f):
			return fmt.Errorf("%q has a wildcard: write the folder itself, such as docs/changes. Only files directly in it count", f)
		case path.IsAbs(f) || path.Clean(f) != f || f == ".." || strings.HasPrefix(f, "../"):
			return fmt.Errorf("%q isn't a folder of the repository: write it from the top, such as docs/changes, without a / at the start or end", f)
		case slices.Contains(folders[:i], f):
			return fmt.Errorf("%q is listed twice. Remove one, then save", f)
		}
	}
	return nil
}

// StandaloneFoldersIn is folders as they are used: a copy when
// StandaloneFoldersError accepts them, else none (fail closed).
func StandaloneFoldersIn(folders []string) []string {
	if len(folders) == 0 || StandaloneFoldersError(folders) != nil {
		return nil
	}
	return slices.Clone(folders)
}

// CleanStandaloneFolders is folders as typed, tidied: spaces around each and
// a / at its end dropped, empty lines and repeats left out. Never nil, so an
// emptied list stays a choice of none.
func CleanStandaloneFolders(folders []string) []string {
	out := []string{}
	for _, f := range folders {
		f = strings.TrimSpace(f)
		if t := strings.TrimSuffix(f, "/"); t != "" {
			f = t
		}
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// NarrowStandaloneFolders is own kept to the folders floor lists too: a
// repository under "only stricter" can only take folders away.
func NarrowStandaloneFolders(floor, own []string) []string {
	floor = StandaloneFoldersIn(floor)
	var out []string
	for _, f := range StandaloneFoldersIn(own) {
		if slices.Contains(floor, f) {
			out = append(out, f)
		}
	}
	return out
}

// AnyInStandalone reports whether one of files sits directly in one of
// folders: only then is it worth finding out which files are new.
func AnyInStandalone(files, folders []string) bool {
	return len(WithoutStandalone(files, files, folders)) < len(files)
}

// WithoutStandalone is files without those that stand alone: listed in added
// (the files surely new) and directly in one of folders. The rest count for
// their folder.
func WithoutStandalone(files, added, folders []string) []string {
	folders = StandaloneFoldersIn(folders)
	if len(folders) == 0 || len(added) == 0 {
		return files
	}
	isNew := make(map[string]bool, len(added))
	for _, f := range added {
		isNew[f] = true
	}
	var out []string
	for _, f := range files {
		if !isNew[f] || !slices.Contains(folders, path.Dir(f)) {
			out = append(out, f)
		}
	}
	return out
}

// StandaloneChanges says what changes in the list from saved to now: a
// folder added is looser, one removed stricter.
func StandaloneChanges(saved, now []string) []Change {
	less := func(from, in []string) (out []string) {
		for _, f := range from {
			if !slices.Contains(in, f) {
				out = append(out, f)
			}
		}
		return out
	}
	var out []Change
	if added := less(now, saved); len(added) > 0 {
		out = append(out, Change{ChangeLooser, "Looser: pull requests that only add files in " + firstFew(added) + " no longer wait for each other there, so two can merge on the same tests."})
	}
	if removed := less(saved, now); len(removed) > 0 {
		out = append(out, Change{ChangeStricter, "Stricter: pull requests that add files in " + firstFew(removed) + " wait for each other again."})
	}
	return out
}
