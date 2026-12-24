package web

import (
	"bytes"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/wording"
)

// Issue templates (#1753): Setup warns when a template in
// .github/ISSUE_TEMPLATE adds the task, urgent or question label. A label a
// template adds makes no task on an issue from someone without write access,
// and the question label holds every new issue back.
//
// The templates are read from the code host only on a push to the default
// branch that changes that folder, and once when the repository is first
// seen (its Setup page is opened and nothing was ever read for it). What was
// read (each template's name, file and labels, never its text) is kept in
// the database, so a restart or another server copy asks nothing again.
// There is no timer.

// IssueTemplateStore keeps what was read of each repository's issue
// templates. *store.DB is one; without it the answers are kept in memory
// only (and read again after a restart).
type IssueTemplateStore interface {
	IssueTemplatesOf(ctx context.Context, repo string) (store.IssueTemplates, bool, error)
	// SaveIssueTemplates keeps t unless what is kept was seen later;
	// saved says whether t was kept.
	SaveIssueTemplates(ctx context.Context, t store.IssueTemplates) (saved bool, err error)
}

// templateTree is the part of a code host's adapter that lists the files
// of a commit (github.Client is one): the templates are found in it.
type templateTree interface {
	TreePaths(ctx context.Context, owner, name, commit string) (paths []string, complete bool, err error)
}

// templateDir is the part of a code host's adapter that lists one folder
// of a commit (github.Client is one): the templates are found by listing
// their folder, not every path of the repository (templateTree, the
// fallback for an adapter without it). found is false when dir isn't a
// folder there.
type templateDir interface {
	DirList(ctx context.Context, owner, name, ref, dir string) (files, dirs []string, found bool, err error)
}

const (
	// templateFolder is where the code host finds issue templates; it
	// reads only the files directly in it.
	templateFolder = ".github/ISSUE_TEMPLATE/"
	// templatesMax is the most templates read in one repository.
	templatesMax = 20
	// templateLabelsMax and templateTextMax bound what is kept of one
	// template: its labels, and the length of its name and of each label.
	templateLabelsMax = 50
	templateTextMax   = 100
	// templateRetry is how long after a failed read a Setup visit reads
	// again (the unknown row's hint says so).
	templateRetry = 15 * time.Minute
	// templateStoreFresh is how long the answer read from the database is
	// used before it is read again (another server copy may have read a
	// push since).
	templateStoreFresh = time.Minute
	// templateReposMax caps the repositories kept in memory.
	templateReposMax = 10000
	// templateReadWait bounds one read of a repository's templates.
	templateReadWait = time.Minute
	// templateReadsAtOnce bounds the reads of the code host under way at
	// once, across repositories.
	templateReadsAtOnce = 2
	// webhookCommitsCap is the most commits GitHub lists in a push's
	// payload; a push that lists this many may have had more.
	webhookCommitsCap = 20
)

// templateRead is one read to make: of branch at commit (both "" for a
// first read: the default branch's head), seen when that commit was pushed
// or the read was asked for.
type templateRead struct {
	branch, commit string
	seen           time.Time
}

// templateEntry is what this copy knows of one repository's templates.
type templateEntry struct {
	t       store.IssueTemplates
	have    bool
	storeAt time.Time // when the database was last read for it (zero: never)
	failed  time.Time // when the last read of the code host failed (zero: it didn't)
	reading bool
	next    *templateRead // a push that came while reading: read after
}

type issueTemplateState struct {
	mu  sync.Mutex
	m   map[string]*templateEntry // lower-case repo
	sem chan struct{}
}

func (s *Server) issueTemplates() *issueTemplateState {
	return s.per.issueTemplates.get(func() *issueTemplateState {
		return &issueTemplateState{m: map[string]*templateEntry{}, sem: make(chan struct{}, templateReadsAtOnce)}
	})
}

// entryLocked is repo's entry, made when missing; over the cap, an entry
// not being read is dropped first.
func (st *issueTemplateState) entryLocked(repo string) *templateEntry {
	k := strings.ToLower(strings.TrimSpace(repo))
	if e, ok := st.m[k]; ok {
		return e
	}
	if len(st.m) >= templateReposMax {
		for other, e := range st.m {
			if !e.reading {
				delete(st.m, other)
				break
			}
		}
	}
	e := &templateEntry{}
	st.m[k] = e
	return e
}

// issueTemplateStore is the database's store, or nil without one.
func (s *Server) issueTemplateStore() IssueTemplateStore {
	if s.Launch.Store == nil {
		return nil
	}
	st, _ := s.Launch.Store.(IssueTemplateStore)
	return st
}

// issueTemplateRows are the Setup rows about repo's issue templates
// (setupcheck.TemplateRows), from what was read before: none while nothing
// was read, or when no template adds the task, urgent or question label;
// the unknown row when the last read failed or the labels can't be read.
// With first, a repository nothing was ever read for (or whose last read
// failed more than templateRetry ago) is read in the background: its first
// sight. Nothing here asks the code host otherwise.
func (s *Server) issueTemplateRows(ctx context.Context, repo string, first bool) []setupcheck.Row {
	if s.RepoFiles == nil {
		return nil
	}
	t, have, failed := s.templatesKnown(ctx, repo)
	if first {
		s.readTemplatesSoon(repo, templateRead{seen: s.now()}, true)
	}
	if !have {
		return templateRowsFor(t, false, failed, config.Config{}, nil)
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	return templateRowsFor(t, true, failed, cfg, err)
}

// templateRowsFor are the rows for templates t (have: they were read;
// failed: the last read failed) under the repository's settings cfg, read
// with cfgErr.
func templateRowsFor(t store.IssueTemplates, have, failed bool, cfg config.Config, cfgErr error) []setupcheck.Row {
	switch {
	case !have && failed, have && cfgErr != nil:
		// Not read, or which labels are the repository's isn't known:
		// never "nothing to fix".
		return setupcheck.TemplateRows(nil, false, "", setupcheck.TemplateLabels{})
	case !have:
		return nil
	}
	list := make([]setupcheck.Template, 0, len(t.Templates))
	for _, x := range t.Templates {
		list = append(list, setupcheck.Template{Name: x.Name, File: x.File, Labels: x.Labels})
	}
	return setupcheck.TemplateRows(list, true, t.Branch, setupcheck.TemplateLabels{
		Task: cfg.Tasks.Label, Urgent: cfg.Tasks.UrgentLabel, Question: cfg.Tasks.QuestionLabel})
}

// templatesKnown is what is known of repo's templates: from memory, or
// from the database once templateStoreFresh has passed. failed is true
// when the last read of the code host failed.
func (s *Server) templatesKnown(ctx context.Context, repo string) (t store.IssueTemplates, have, failed bool) {
	st := s.issueTemplates()
	now := s.now()
	st.mu.Lock()
	e := st.entryLocked(repo)
	db := s.issueTemplateStore()
	due := db != nil && (e.storeAt.IsZero() || now.Sub(e.storeAt) >= templateStoreFresh)
	if due {
		e.storeAt = now // one database read per repository at a time
	}
	t, have, failed = e.t, e.have, !e.failed.IsZero()
	st.mu.Unlock()
	if !due {
		return t, have, failed
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	got, ok, err := db.IssueTemplatesOf(rctx, repo)
	if err != nil {
		// Kept as known here; read again later.
		return t, have, failed
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if ok && (!e.have || !got.Seen.Before(e.t.Seen)) {
		e.t, e.have = got, true
	}
	return e.t, e.have, !e.failed.IsZero()
}

// readTemplatesSoon reads repo's templates in the background. A first
// read (first) is skipped when they were read already, or the last read
// failed less than templateRetry ago. A push's read is skipped when that
// commit was read already; one that comes while a read is under way is read
// after it.
func (s *Server) readTemplatesSoon(repo string, rd templateRead, first bool) {
	st := s.issueTemplates()
	now := s.now()
	st.mu.Lock()
	e := st.entryLocked(repo)
	switch {
	case e.reading:
		if !first {
			e.next = &rd
		}
		st.mu.Unlock()
		return
	case first && (e.have || !e.failed.IsZero() && now.Sub(e.failed) < templateRetry):
		st.mu.Unlock()
		return
	case !first && e.have && rd.commit != "" && strings.EqualFold(e.t.Commit, rd.commit):
		st.mu.Unlock()
		return
	}
	e.reading = true
	st.mu.Unlock()
	s.goBackground("issue templates: read", func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), templateReadWait)
			st.sem <- struct{}{}
			t, saved, err := s.readIssueTemplates(ctx, repo, rd)
			<-st.sem
			cancel()
			st.mu.Lock()
			if err != nil {
				e.failed = s.now()
				s.Log.Warn("issue templates: couldn't read them", "repo", repo, "err", err)
			} else {
				e.failed = time.Time{}
				switch {
				case saved && (!e.have || !t.Seen.Before(e.t.Seen)):
					e.t, e.have = t, true
				case !saved:
					e.storeAt = time.Time{} // a newer read is kept: read it next
				}
			}
			if e.next == nil {
				e.reading = false
				st.mu.Unlock()
				return
			}
			rd, e.next = *e.next, nil
			st.mu.Unlock()
		}
	})
}

// errNoTemplateTree is readIssueTemplates' error when the code host's
// adapter can't list a commit's files.
var errNoTemplateTree = errors.New("the code host's adapter can't list a commit's files")

// readIssueTemplates reads repo's issue templates as rd says and keeps
// them in the database (saved is false when a newer read is kept there;
// true without a database). Only each template's name and labels are read
// from it.
func (s *Server) readIssueTemplates(ctx context.Context, repo string, rd templateRead) (t store.IssueTemplates, saved bool, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	dir, dirOK := s.RepoFiles.(templateDir)
	tree, treeOK := s.RepoFiles.(templateTree)
	if !ok || (!dirOK && !treeOK) {
		return t, false, errNoTemplateTree
	}
	if rd.commit == "" {
		if rd.branch, rd.commit, err = s.RepoFiles.DefaultHead(ctx, owner, name); err != nil {
			return t, false, err
		}
	}
	var paths []string
	complete := true
	if dirOK {
		paths, err = templateFolderPaths(ctx, dir, owner, name, rd.commit)
	} else {
		paths, complete, err = tree.TreePaths(ctx, owner, name, rd.commit)
	}
	if err != nil {
		return t, false, err
	}
	files := templatePaths(paths)
	if !complete && len(files) == 0 {
		// The list was cut short: the templates may be among the rest.
		return t, false, errors.New("the code host cut the list of files short")
	}
	t = store.IssueTemplates{Repo: repo, Branch: rd.branch, Commit: rd.commit, Seen: rd.seen, Templates: []store.IssueTemplate{}}
	for _, f := range files {
		body, found, err := s.RepoFiles.ReadFile(ctx, owner, name, rd.commit, f)
		if err != nil {
			return store.IssueTemplates{}, false, err
		}
		if found {
			t.Templates = append(t.Templates, templateOf(f, body))
		}
	}
	db := s.issueTemplateStore()
	if db == nil {
		return t, true, nil
	}
	saved, err = db.SaveIssueTemplates(ctx, t)
	if err != nil {
		// Kept in memory only: a restart reads them again.
		s.Log.Warn("issue templates: couldn't save them", "repo", repo, "err", err)
		return t, true, nil
	}
	return t, saved, nil
}

// templateFolderPaths lists the files in templateFolder at commit, in
// any case as templatePaths matches it, by listing folders rather than
// the whole tree: the folder by its usual name first (one read), and only
// when it isn't there the folders above it, for the same names in
// another case.
func templateFolderPaths(ctx context.Context, d templateDir, owner, name, commit string) ([]string, error) {
	gh, folder := path.Split(strings.TrimSuffix(templateFolder, "/")) // ".github/", "ISSUE_TEMPLATE"
	gh = strings.TrimSuffix(gh, "/")
	files, _, found, err := d.DirList(ctx, owner, name, commit, gh+"/"+folder)
	if err != nil {
		return nil, err
	}
	if found {
		return joinPaths(gh+"/"+folder, files), nil
	}
	// Not by its usual name: the .github folders, in any case.
	var parents []string
	_, dirs, found, err := d.DirList(ctx, owner, name, commit, gh)
	switch {
	case err != nil:
		return nil, err
	case found:
		parents = []string{gh}
	default:
		_, top, _, err := d.DirList(ctx, owner, name, commit, "")
		if err != nil {
			return nil, err
		}
		for _, n := range top {
			if strings.EqualFold(n, gh) && n != gh {
				parents = append(parents, n)
			}
		}
	}
	var out []string
	for _, p := range parents {
		if p != gh {
			if _, dirs, _, err = d.DirList(ctx, owner, name, commit, p); err != nil {
				return nil, err
			}
		}
		for _, n := range dirs {
			if !strings.EqualFold(n, folder) || (p == gh && n == folder) {
				continue
			}
			files, _, _, err := d.DirList(ctx, owner, name, commit, p+"/"+n)
			if err != nil {
				return nil, err
			}
			out = append(out, joinPaths(p+"/"+n, files)...)
		}
	}
	return out, nil
}

// joinPaths is each name in dir.
func joinPaths(dir string, names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, dir+"/"+n)
	}
	return out
}

// templatePaths are the issue templates among a commit's paths: the
// Markdown and YAML files directly in templateFolder (in any case), but
// not its config file, sorted, at most templatesMax.
func templatePaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if len(p) <= len(templateFolder) || !strings.EqualFold(p[:len(templateFolder)], templateFolder) {
			continue
		}
		base := p[len(templateFolder):]
		if strings.Contains(base, "/") {
			continue
		}
		lower := strings.ToLower(base)
		switch path.Ext(lower) {
		case ".md", ".yml", ".yaml":
		default:
			continue
		}
		if lower == "config.yml" || lower == "config.yaml" {
			continue
		}
		out = append(out, p)
	}
	slices.Sort(out)
	if len(out) > templatesMax {
		out = out[:templatesMax]
	}
	return out
}

// templateOf reads one template's name and labels: the front matter of a
// Markdown template, the top-level keys of an issue form. The rest of the
// text is never read. A template that can't be read adds no labels, and
// one without a name is named by its file.
func templateOf(file string, body []byte) store.IssueTemplate {
	base := path.Base(file)
	doc := body
	if strings.EqualFold(path.Ext(base), ".md") {
		doc = frontMatter(body)
	}
	var v struct {
		Name   yaml.Node `yaml:"name"`
		Labels yaml.Node `yaml:"labels"`
	}
	if yaml.Unmarshal(doc, &v) != nil {
		v.Name, v.Labels = yaml.Node{}, yaml.Node{}
	}
	t := store.IssueTemplate{File: file, Labels: []string{}}
	if v.Name.Kind == yaml.ScalarNode {
		t.Name = wording.Clip(strings.TrimSpace(v.Name.Value), templateTextMax)
	}
	if t.Name == "" {
		t.Name = wording.Clip(strings.TrimSuffix(base, path.Ext(base)), templateTextMax)
	}
	var raw []string
	switch v.Labels.Kind {
	case yaml.ScalarNode:
		raw = strings.Split(v.Labels.Value, ",")
	case yaml.SequenceNode:
		for _, n := range v.Labels.Content {
			if n.Kind == yaml.ScalarNode {
				raw = append(raw, n.Value)
			}
		}
	}
	for _, l := range raw {
		l = wording.Clip(strings.TrimSpace(l), templateTextMax)
		if l == "" || slices.ContainsFunc(t.Labels, func(x string) bool { return strings.EqualFold(x, l) }) {
			continue
		}
		if len(t.Labels) == templateLabelsMax {
			break
		}
		t.Labels = append(t.Labels, l)
	}
	return t
}

// frontMatter is the YAML between a Markdown file's first two "---"
// lines, or nil when it starts with none.
func frontMatter(body []byte) []byte {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
	first, rest, ok := bytes.Cut(body, []byte("\n"))
	if !ok || string(bytes.TrimSpace(first)) != "---" {
		return nil
	}
	var out []byte
	for len(rest) > 0 {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte("\n"))
		if string(bytes.TrimSpace(line)) == "---" {
			return out
		}
		out = append(append(out, line...), '\n')
	}
	return nil // never closed: not front matter
}

// issueTemplatesAfterPush reads repo's templates again after a push to its
// default branch (branch) whose commits added, changed or removed a file in
// templateFolder, at the pushed head after, seen at. A forced push reads
// them too: its commits needn't list what changed. So does one that lists
// as many commits as the payload can hold.
func (s *Server) issueTemplatesAfterPush(repo, branch, after string, forced bool, changed []webhookCommit, at time.Time) {
	if s.RepoFiles == nil || strings.Trim(after, "0") == "" {
		return
	}
	inFolder := func(f string) bool {
		return len(f) > len(templateFolder) && strings.EqualFold(f[:len(templateFolder)], templateFolder)
	}
	// GitHub lists at most 20 commits of a push: a list that long may be
	// cut short, so a template change among the rest would be missed. It
	// counts as a forced push (#3644).
	touched := forced || len(changed) >= webhookCommitsCap || slices.ContainsFunc(changed, func(c webhookCommit) bool {
		return slices.ContainsFunc(c.Added, inFolder) || slices.ContainsFunc(c.Modified, inFolder) || slices.ContainsFunc(c.Removed, inFolder)
	})
	if touched {
		s.readTemplatesSoon(repo, templateRead{branch: branch, commit: after, seen: at}, false)
	}
}
