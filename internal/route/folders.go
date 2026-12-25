package route

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// Most open pull requests per folder (pace.max_open_per_folder; #6451).
// Mergepace keeps tasks apart by file but merges one pull request per
// folder per CI run, so file-disjoint tasks in one folder would all be
// handed out and then merge in single file, each one brought up to date
// and tested again. next_task therefore hands out a task only while every
// folder its Paths touch has fewer open agent pull requests plus claims
// than the limit, and among free tasks it prefers the ones whose folders
// have nothing open.
//
// A folder is a file's directory (in Go, its package). testdata belongs to
// the folder above it. A glob counts as the folder before its first
// wildcard; one that can reach below it (`dir/**`, `dir/*/x`) covers the
// folders under it as well. Nothing here reads the git host: it counts the
// pull requests and claims next_task already has.

// SkipFolderBusy is a Skip.Kind and the code of its task_held: the task
// waits because a folder it changes has the most open pull requests and
// claims the repository allows.
const SkipFolderBusy = "folder_busy"

// folderRef is one folder a path touches.
type folderRef struct {
	dir string // "." for the top folder
	// deep: the path can reach the folders below dir too (a `**` glob).
	deep bool
}

// FileFolder is the folder a change to the file changes (its directory;
// testdata belongs to the folder above it), the one rule the one pull
// request per folder checks share. all is true for a top level file, which
// counts for every folder.
func FileFolder(file string) (dir string, all bool) {
	dir = folderOfPath(strings.TrimSuffix(file, "/")).dir
	return dir, dir == "."
}

func folderOfPath(p string) folderRef {
	p = strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
	dirPath := strings.HasSuffix(p, "/")
	segs := strings.Split(strings.Trim(p, "/"), "/")
	cut, deep := len(segs)-1, false // the last segment is the file
	if dirPath {
		cut, deep = len(segs), true
	}
	for i, s := range segs {
		if i >= cut {
			break
		}
		if s == "testdata" {
			cut, deep = i, false
			break
		}
		if strings.ContainsAny(s, "*?[{") {
			cut, deep = i, true
			break
		}
	}
	if cut == len(segs)-1 && strings.Contains(segs[len(segs)-1], "**") {
		deep = true
	}
	dir := strings.Join(segs[:max(cut, 0)], "/")
	if dir == "" {
		dir = "."
	}
	return folderRef{dir: dir, deep: deep}
}

// DocsOnly says whether p is a Markdown file or an image, which changes no
// folder for the one-pull-request-per-folder rule unless it sits next to
// other kinds of file (the fresh base rule's docsFacts; here a task's own
// Paths count none).
func DocsOnly(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".ico":
		return true
	}
	return false
}

// foldersOf lists the distinct folders of paths; Markdown files and images
// name none.
func foldersOf(paths []string) []folderRef {
	var out []folderRef
	seen := map[folderRef]bool{}
	for _, p := range paths {
		if DocsOnly(p) {
			continue
		}
		f := folderOfPath(p)
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// under says whether dir is inside parent (or is it).
func under(dir, parent string) bool {
	return parent == "." || dir == parent || strings.HasPrefix(dir, parent+"/")
}

// touches says whether a and b are the same folder, or one reaches the
// other (a deep one over a folder below it).
func (a folderRef) touches(b folderRef) bool {
	switch {
	case a.dir == b.dir:
		return true
	case a.deep && under(b.dir, a.dir):
		return true
	case b.deep && under(a.dir, b.dir):
		return true
	}
	return false
}

// folderWork is the open agent pull requests and claims, each with its
// folders, counted once per task: a claim whose pull request is open
// doesn't count twice.
type folderWork [][]folderRef

// folderWorkOf reads folderWork from busy (the pull requests and claims
// next_task sees). People's pull requests and work done elsewhere don't
// count: only agents' work queues for merging here.
func folderWorkOf(busy []InFlight) folderWork {
	closed := map[string]bool{}
	for _, f := range busy {
		if f.agent && f.PR != 0 {
			for _, n := range f.closes {
				closed["#"+strconv.Itoa(n)] = true
			}
			for _, n := range f.partOf {
				closed["#"+strconv.Itoa(n)] = true
			}
		}
	}
	var w folderWork
	for _, f := range busy {
		switch {
		case f.doneBy != 0 || f.SetAside != "" || len(f.Paths) == 0:
		case f.agent && f.PR != 0:
			w = append(w, foldersOf(f.Paths))
		case f.PR == 0 && f.holds != "" && !closed[f.holds] && f.reservedFor == "":
			w = append(w, foldersOf(f.Paths))
		}
	}
	return w
}

// open is how many pull requests and claims touch folder f.
func (w folderWork) open(f folderRef) int {
	n := 0
	for _, fs := range w {
		for _, g := range fs {
			if g.touches(f) {
				n++
				break
			}
		}
	}
	return n
}

// busiest is the first folder of paths with at least limit open, and how
// many are open there; ok is false when none is.
func (w folderWork) busiest(paths []string, limit int) (folder string, open int, ok bool) {
	for _, f := range foldersOf(paths) {
		if n := w.open(f); n >= limit && n > open {
			folder, open, ok = f.dir, n, true
		}
	}
	return folder, open, ok
}

// idle says whether no folder of paths has anything open.
func (w folderWork) idle(paths []string) bool {
	for _, f := range foldersOf(paths) {
		if w.open(f) > 0 {
			return false
		}
	}
	return true
}

// folderBusyWith is the words for a folder at its limit.
func folderBusyWith(folder string, open int) string {
	return SkipFolderBusy + ": " + folder + " (" + strconv.Itoa(open) + " open)"
}

// folderBusySkip is the skip for t when a folder of its Paths already has
// the most open pull requests and claims cfg allows. A task without Paths
// is unaffected.
func folderBusySkip(t Task, w folderWork, cfg config.Config) (Skip, bool) {
	if len(t.Paths) == 0 || len(w) == 0 {
		return Skip{}, false
	}
	folder, open, ok := w.busiest(t.Paths, cfg.OpenPerFolder())
	if !ok {
		return Skip{}, false
	}
	return Skip{Task: t.Ref, With: folderBusyWith(folder, open) + ": it waits until a pull request there merges",
		Kind: SkipFolderBusy, folder: folder, folderOpen: open}, true
}

// spreadFolders puts the tasks whose folders have nothing open first (a
// task without Paths isn't one of them), each part in its own order: work
// goes where nothing queues for merging. It chooses only among tasks of one
// priority and focus label (sameGroup).
func spreadFolders(tasks []Task, w folderWork) []Task {
	if len(w) == 0 || len(tasks) < 2 {
		return tasks
	}
	return eachGroup(tasks, func(group []Task) []Task {
		out := make([]Task, 0, len(group))
		var rest []Task
		for _, t := range group {
			if len(t.Paths) > 0 && w.idle(t.Paths) {
				out = append(out, t)
			} else {
				rest = append(rest, t)
			}
		}
		return append(out, rest...)
	})
}

// FolderLoad is one folder with open agent pull requests or claims.
type FolderLoad struct {
	Folder string `json:"folder"`
	Open   int    `json:"open"`
	// Waiting is how many free tasks wait because of it.
	Waiting int `json:"waiting"`
}

// MaxFolders is the most busy folders a Queue lists.
const MaxFolders = 10

// busyFolders lists the folders with at least limit open, with the tasks
// waiting for each (waits, by folder), the most open first.
func (w folderWork) busyFolders(limit int, waits map[string]int) []FolderLoad {
	seen := map[string]bool{}
	var out []FolderLoad
	for _, fs := range w {
		for _, f := range fs {
			if seen[f.dir] {
				continue
			}
			seen[f.dir] = true
			if n := w.open(folderRef{dir: f.dir}); n >= limit {
				out = append(out, FolderLoad{Folder: f.dir, Open: n, Waiting: waits[f.dir]})
			}
		}
	}
	slices.SortFunc(out, func(a, b FolderLoad) int {
		return cmp.Or(cmp.Compare(b.Open, a.Open), cmp.Compare(a.Folder, b.Folder))
	})
	if len(out) > MaxFolders {
		out = out[:MaxFolders]
	}
	return out
}

// Words says the folder's load in plain words: "internal/web: 2 open, 6
// tasks wait".
func (l FolderLoad) Words() string {
	s := l.Folder + ": " + strconv.Itoa(l.Open) + " open"
	switch l.Waiting {
	case 0:
	case 1:
		s += ", 1 task waits"
	default:
		s += ", " + strconv.Itoa(l.Waiting) + " tasks wait"
	}
	return s
}
