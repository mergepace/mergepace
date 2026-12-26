package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/repofiles"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// "Add them" on the Repository files step of Set up (docs/design/projects,
// "Files a repository should have", "An agent writes them, in one pull
// request"). One press makes the one task on Mergepace's own list, with a
// ref per repository (route.RepoFilesRef), so there is never a second open
// one. Mergepace writes nothing to the repository: the builder pushes with
// its own access.

// The Setup button that makes the task (/r/{owner}/{name}/setup/repo-files).
const setupRepoFilesTask = "repo-files"

// How the step stands.
type repoFilesTaskState int

const (
	// repoTaskNone: no task yet, or its pull request merged and files are
	// still missing: "Add them".
	repoTaskNone repoFilesTaskState = iota
	// repoTaskOpen: an agent is adding them.
	repoTaskOpen
	// repoTaskClosed: the pull request was closed without merging: "Make
	// again".
	repoTaskClosed
)

// repoFilesTaskView is what the step offers: the task's state and, before
// it is made, the picks Mergepace can't find out itself.
type repoFilesTaskView struct {
	State repoFilesTaskState
	// Href is the task's page; PR is its pull request's page, once there is
	// one ("" until then).
	Href, PR string
	// Fields are the picks asked first, each only when its file is missing.
	Fields []setupField
	// Nothing: no file is to be added (nothing is missing, or the only
	// ones left need an answer that can't be asked).
	Nothing bool
}

// setupField is a pick or a typed answer in a button's form.
type setupField struct {
	Name, Label string
	// Options make it a pick; without them it is a line of text.
	Options []setupOption
	// Multi makes Options tick boxes: any number can be picked.
	Multi       bool
	Placeholder string
	Hint        string
}

// setupOption is one choice of a pick.
type setupOption struct{ Value, Text string }

// The licenses on offer: the common ones, then "Not open source". The
// value is what the task says the file holds.
var repoLicenses = []setupOption{
	{"", "Not now"},
	{"MIT", "MIT"},
	{"Apache-2.0", "Apache 2.0"},
	{"BSD-3-Clause", "BSD 3-Clause"},
	{"MPL-2.0", "Mozilla Public License 2.0"},
	{"GPL-3.0", "GNU GPL 3.0"},
	{repofiles.LicenseNone, "Not open source"},
}

var ownerForm = regexp.MustCompile(`^@[A-Za-z0-9][A-Za-z0-9-]{0,38}(?:/[A-Za-z0-9][A-Za-z0-9._-]{0,99})?$`)

const repoOwnersMax = 20

// repoFilesResults is the row's findings as repofiles.Check gave them.
func repoFilesResults(row setupcheck.Row) []repofiles.Result {
	if row.Files == nil {
		return nil
	}
	var out []repofiles.Result
	for _, f := range row.Files.Kinds {
		r := repofiles.Result{Kind: f.Kind, Why: f.Why, VendorFiles: f.Vendor}
		switch f.Status {
		case setupcheck.FilePresent:
			r.Status = repofiles.Present
		case setupcheck.FileMissing:
			r.Status = repofiles.Missing
		default:
			r.Status = repofiles.CantCheck
		}
		if f.Kind == "gitignore_secrets" && f.Why != "" {
			r.Paths = []string{".gitignore"} // lines to add, not a file to write
		}
		out = append(out, r)
	}
	return out
}

// repoFilesInput is what the task needs besides the findings: each kind's
// level in force and the vendor files, and the answers.
func (s *Server) repoFilesInput(v *repoFilesView, ans repofiles.TaskInput) repofiles.TaskInput {
	ans.Levels = map[string]repofiles.Level{}
	for _, k := range repofiles.Default().Kinds() {
		switch v.level(k.Name) {
		case config.RepoFileRequired:
			ans.Levels[k.Name] = repofiles.Required
		case config.RepoFileRecommended:
			ans.Levels[k.Name] = repofiles.Recommended
		}
	}
	ans.VendorFiles = s.repoFilesVendor
	return ans
}

// repoFilesTaskFor is what the step offers repo: where its task stands
// (read from the list, so a restart or another copy says the same) and the
// picks. nil: nothing to offer (no list, or the files can't be told).
func (s *Server) repoFilesTaskFor(ctx context.Context, repo string, row setupcheck.Row, v *repoFilesView) *repoFilesTaskView {
	b := s.ownList()
	if b == nil || v == nil || v.Unread != "" || row.Files == nil {
		return nil
	}
	st, err := b.RepoFilesState(ctx, repo)
	if err != nil {
		s.Log.Warn("setup: reading the repository files task", "repo", repo, "err", err)
		return nil
	}
	out := &repoFilesTaskView{Href: "/r/" + repo + "/tasks"}
	switch {
	case st.Open:
		out.State = repoTaskOpen
		out.PR = s.repoFilesPull(ctx, repo, st.Ref)
		return out
	case st.Closed:
		out.State = repoTaskClosed
	}
	task, made := repofiles.Task(repoFilesResults(row), s.repoFilesInput(v, repofiles.TaskInput{}))
	for _, q := range task.Open {
		out.Fields = append(out.Fields, s.repoFilesField(ctx, repo, q))
	}
	out.Nothing = !made && len(task.Open) == 0
	return out
}

// repoFilesField is the pick that answers q.
func (s *Server) repoFilesField(ctx context.Context, repo string, q repofiles.Question) setupField {
	switch q.Kind {
	case "license":
		return setupField{Name: "license", Label: q.Ask, Options: repoLicenses}
	case "security":
		return setupField{Name: "security", Label: q.Ask, Placeholder: "security@example.com",
			Hint: "An email address people can write to. Leave it empty to skip SECURITY.md for now."}
	}
	public := ""
	if private, ok := s.knownPrivate(repo); !ok || !private {
		public = " This file will be public."
	}
	if logins := s.repoOwnerPicks(ctx, repo); len(logins) > 0 {
		f := setupField{Name: "owners", Label: q.Ask, Multi: true,
			Hint: "Tick the people with write access who should review changes. Tick none to skip CODEOWNERS for now." + public}
		for _, l := range logins {
			f.Options = append(f.Options, setupOption{"@" + l, "@" + l})
		}
		return f
	}
	// The people with write access can't be listed just now: a typed line,
	// checked against the same form.
	return setupField{Name: "owners", Label: q.Ask, Placeholder: "@name @org/team",
		Hint: "Accounts or teams that own the code, like @name or @org/team, separated by spaces. Leave it empty to skip CODEOWNERS for now." + public}
}

// repoOwnerPicks is the accounts an admin can pick as owners: those with
// write access (the kept list of who can approve), at most
// repoOwnersMax. nil when the list isn't known.
func (s *Server) repoOwnerPicks(ctx context.Context, repo string) []string {
	policy, _ := s.policyChecked(ctx, repo)
	logins, ok := s.approverLogins(ctx, repo, policy.Reviewers)
	if !ok {
		return nil
	}
	return logins[:min(len(logins), repoOwnersMax)]
}

// repoFilesPull is the page of the open pull request that is this task's:
// one whose files are all among the task's.
func (s *Server) repoFilesPull(ctx context.Context, repo, ref string) string {
	b := s.ownList()
	if b == nil || s.Router == nil {
		return ""
	}
	tasks, err := b.Tasks(ctx, repo)
	if err != nil {
		return ""
	}
	var paths []string
	for _, t := range tasks {
		if t.Ref == ref {
			paths = t.Paths
		}
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil || len(paths) == 0 {
		return ""
	}
	for _, f := range st.InFlight {
		if f.PR > 0 && len(f.Paths) > 0 && !slices.ContainsFunc(f.Paths, func(p string) bool { return !slices.Contains(paths, p) }) {
			return pullURL(linksOf(s), repo, f.PR)
		}
	}
	return ""
}

// repoFilesWords is the step's sentence once the task is open or its pull
// request was closed.
func repoFilesWords(detail string, t *repoFilesTaskView) string {
	if t == nil {
		return detail
	}
	switch t.State {
	case repoTaskOpen:
		return "An agent is adding them."
	case repoTaskClosed:
		return strings.TrimSpace(detail + " The pull request that added them was closed without merging. Nothing is made again until you press Make again.")
	}
	return detail
}

// repoFilesAnswers reads the picks of the button's form. A pick left empty
// leaves its file out. problem says what to fix.
func (s *Server) repoFilesAnswers(r *http.Request, repo string) (in repofiles.TaskInput, problem string) {
	lic := strings.TrimSpace(r.PostFormValue("license"))
	if lic != "" && !slices.ContainsFunc(repoLicenses, func(o setupOption) bool { return o.Value == lic }) {
		return in, "Pick a license from the list, or leave it as Not now."
	}
	in.License = lic
	if sec := strings.TrimSpace(r.PostFormValue("security")); sec != "" {
		a, err := mail.ParseAddress(sec)
		if err != nil || a.Name != "" || a.Address != sec || len(sec) > 254 {
			return in, "Write the security contact as an email address, like security@example.com, or leave it empty."
		}
		in.SecurityChannel = sec
	}
	owners := r.PostForm["owners"]
	if len(owners) == 1 {
		owners = strings.Fields(owners[0])
	}
	picks := s.repoOwnerPicks(r.Context(), repo)
	if len(owners) > repoOwnersMax {
		return in, "That's more than 20 owners. List the few accounts or teams that should review changes."
	}
	for _, o := range owners {
		if !ownerForm.MatchString(o) {
			return in, "Write each owner as @name or @org/team, separated by spaces."
		}
		if len(picks) > 0 && !containsFold(picks, strings.TrimPrefix(o, "@")) {
			return in, "Pick the owners from the list of people with write access."
		}
		if !slices.Contains(in.Owners, o) {
			in.Owners = append(in.Owners, o)
		}
	}
	return in, ""
}

// makeRepoFilesTask is the press of Add them (or Make again): it makes the
// one task, unless one is open already (a second press, or two at once,
// makes none). problem says in plain words why nothing was made.
func (s *Server) makeRepoFilesTask(r *http.Request, repo, who string) (problem string) {
	ctx := r.Context()
	b := s.ownList()
	if b == nil {
		return "Mergepace's task list needs the database, so it can't make the task yet. Ask whoever runs this server to connect it."
	}
	rows, _, ok := s.Setup.Latest(repo)
	var row setupcheck.Row
	for _, x := range rows {
		if ok && x.Key == setupcheck.KeyRepoFiles {
			row = x
		}
	}
	v := s.repoFilesInForce(ctx, repo)
	if row.Files == nil || v.Unread != "" {
		return "Mergepace can't check the files just now. Reload in a minute, then press it again."
	}
	ans, problem := s.repoFilesAnswers(r, repo)
	if problem != "" {
		return problem
	}
	task, made := repofiles.Task(repoFilesResults(row), s.repoFilesInput(&v, ans))
	if !made {
		if len(task.Open) > 0 {
			return "Answer at least one question, so there is a file to add."
		}
		return "Nothing is missing that an agent can add."
	}
	st, err := b.RepoFilesState(ctx, repo)
	if err != nil {
		s.Log.Warn("setup: reading the repository files task", "repo", repo, "err", err)
		return "Mergepace couldn't read its task list. Try again in a minute."
	}
	if st.Open {
		return "" // an agent is adding them already: nothing more to make
	}
	_, err = b.Put(ctx, repo, who, route.TaskInput{
		Ref:      st.Next,
		Title:    task.Title,
		Paths:    task.Paths,
		DoneWhen: task.Body + "\nOpen one pull request. Its description says \"Fixes " + st.Next + "\".",
	})
	var te *route.TaskError
	switch {
	case errors.As(err, &te):
		return te.Message
	case err != nil:
		s.Log.Warn("setup: making the repository files task", "repo", repo, "err", err)
		return "Mergepace couldn't make the task. Try again in a minute."
	}
	return ""
}

// repoFilesClosed is told that a pull request of repo's own was closed
// without merging, with its description body: an open task it says it fixes
// is ended and shows Make again. Only the fixed refs of the files task
// count; the text is from outside and is read for nothing else.
func (s *Server) repoFilesClosed(ctx context.Context, repo, body string) {
	b := s.ownList()
	if b == nil {
		return
	}
	for _, ref := range route.ClosingRefs(body) {
		if !route.IsRepoFilesRef(ref) {
			continue
		}
		if err := b.Closed(ctx, repo, ref); err != nil {
			s.Log.Warn("couldn't end a closed pull request's files task", "repo", repo, "task", ref, "err", err)
		}
	}
}

// autoRepoFilesTask makes the repository files task without a click when a
// check round finds a required kind missing (docs/design/projects,
// "Required kinds"): only for kinds an admin or the server file set to
// required, only in a mode that hands out tasks (on Watch only the step shows
// what would be added, and the next check after the mode changes makes it),
// and only the first time: once a task has been made (open, merged or closed
// without merging) a person's "Add them" or "Make again" makes the next one,
// so a check that runs before the merged files show up never makes a second.
// A required license or security with no answer is left out (needsAnswer says
// it on Today); the task never guesses a file. Two server copies noticing at
// once put the same ref, so there is one task.
func (s *Server) autoRepoFilesTask(ctx context.Context, repo string, results []repofiles.Result) {
	b := s.ownList()
	if b == nil {
		return
	}
	if m, known := s.modeOf(repo); !known || m == settings.ModeWatch {
		return
	}
	v := s.repoFilesInForce(ctx, repo)
	if v.Unread != "" {
		return
	}
	in := s.repoFilesInput(&v, repofiles.TaskInput{})
	for kind, l := range in.Levels {
		if l != repofiles.Required {
			delete(in.Levels, kind) // recommended kinds wait for "Add them"
		}
	}
	task, made := repofiles.Task(results, in)
	if !made {
		return
	}
	st, err := b.RepoFilesState(ctx, repo)
	if err != nil {
		s.Log.Warn("setup: reading the repository files task", "repo", repo, "err", err)
		return
	}
	if st.Ref != "" {
		return
	}
	_, err = b.Put(ctx, repo, "Mergepace", route.TaskInput{
		Ref:      st.Next,
		Title:    task.Title,
		Paths:    task.Paths,
		DoneWhen: task.Body + "\nOpen one pull request. Its description says \"Fixes " + st.Next + "\".",
	})
	if err != nil {
		s.Log.Warn("setup: making the required repository files task", "repo", repo, "err", err)
	}
}

// requiredAsks are the questions a required kind is waiting on that only a
// person can answer (license, security, owners): none for a kind that isn't required
// or isn't missing, so Today never asks for a file nobody requires.
// codeowners is asked too: a required one with no owners is never made.
func (s *Server) requiredAsks(ctx context.Context, repo string) []repofiles.Question {
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return nil
	}
	var row setupcheck.Row
	for _, x := range rows {
		if x.Key == setupcheck.KeyRepoFiles {
			row = x
		}
	}
	v := s.repoFilesInForce(ctx, repo)
	if row.Files == nil || v.Unread != "" {
		return nil
	}
	in := s.repoFilesInput(&v, repofiles.TaskInput{})
	for kind, l := range in.Levels {
		if l != repofiles.Required || !slices.Contains([]string{"license", "security", "codeowners"}, kind) {
			delete(in.Levels, kind)
		}
	}
	task, _ := repofiles.Task(repoFilesResults(row), in)
	return task.Open
}

// ---- What the check found ---------------------------------------------------

// The Repository files step of Set up (docs/design/projects, "Files a
// repository should have", Setup row). The checker keeps what each kind was
// found to be (setupcheck.KeyRepoFiles); the words are made here, from the
// level each kind has now, so a changed setting shows at once and nothing
// is read again. The step is optional: it never counts against "Setup is
// done" and blocks no task or merge.

// repoFilesView is the setting in force for one repository.
type repoFilesView struct {
	// Levels is each kind's level (required, recommended or off); a kind
	// left out is recommended.
	Levels map[string]string
	// By is who sets a required kind, in words ("organization fabrikam").
	By map[string]string
	// Unread says why the setting couldn't be read ("" when it was). The
	// step then says it can't check, and lists nothing as missing.
	Unread string
	// Refused are lines of the repository's own .mergepace.yml that don't
	// count there (config.RepoAppErrors), from its last read: never a new
	// read for the page.
	Refused []string
}

// repoFileLabelOf is a kind as people read it: its file name.
func repoFileLabelOf(kind string) string {
	switch kind {
	case "ci_tests":
		return "tests in CI"
	}
	for _, k := range repofiles.Default().Kinds() {
		if k.Name == kind && k.File != "" {
			return k.File
		}
	}
	return kind
}

// levelWords says whose level ref is.
func levelWords(ref levels.Ref) string {
	switch ref.Kind {
	case levels.Org:
		return "the workspace"
	case levels.Group:
		return "project " + ref.Name
	case levels.Server:
		return "this server"
	}
	return "this repository"
}

// repoFilesInForce is repo's repo_files setting in force and who sets each
// required kind: the top-most level whose own value is the one in force.
// Unread says why it couldn't be read; Refused is what the repository's
// own file says that doesn't count there.
func (s *Server) repoFilesInForce(ctx context.Context, repo string) (v repoFilesView) {
	// Refused comes from the read kept for the status issue
	// (repoAlertsFor): nothing is read for the page, and nothing is said
	// before the first read.
	defer func() {
		if a, ok := s.statusIssue.getAlerts(repo); ok && a.AppErrorsRefused != "" {
			v.Refused = []string{a.AppErrorsRefused}
		}
	}()
	server, _ := s.serverLevel()
	v = repoFilesView{Levels: s.Settings.Base.RepoFilesInForce(), By: map[string]string{}}
	chain := levels.Chain{}
	if s.levelsOn(ctx) {
		db := s.levelsStore()
		if db == nil {
			return repoFilesView{Unread: "the settings aren't loaded yet. Reload in a minute"}
		}
		rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
		defer cancel()
		r, err := s.levelsRepo(rctx, repo, s.readRepoID(rctx, repo))
		if err != nil && !errors.Is(err, settings.ErrRepoIDUnknown) {
			return repoFilesView{Unread: "the settings couldn't be read. Reload to try again"}
		}
		if err == nil {
			sc, err := db.ReadChain(rctx, r)
			if err != nil {
				return repoFilesView{Unread: "the settings couldn't be read. Reload to try again"}
			}
			chain = sc.Chain()
		}
	}
	eff, err := levels.Resolve(chain, server)
	if err != nil {
		return repoFilesView{Unread: "the settings can't be used. Fix them on the Merging page"}
	}
	// The server's file is the base; the levels below it win kind by kind.
	if m, ok := eff.Get(levels.RepoFiles).Value.(map[string]string); ok {
		for k, x := range m {
			v.Levels[k] = x
		}
	}
	// The server's own value is a level too, named last (it is the base).
	own := []*levels.Level{chain.Org, chain.Repo, {Ref: levels.Ref{Kind: levels.Server}, Settings: map[levels.Setting]levels.Entry{
		levels.RepoFiles: {Value: s.Settings.Base.RepoFilesInForce()}}}}
	for kind, lvl := range v.Levels {
		if config.CleanRepoFile(lvl) != config.RepoFileRequired {
			continue
		}
		for _, l := range own {
			if l == nil {
				continue
			}
			if m, ok := l.Settings[levels.RepoFiles].Value.(map[string]string); ok && m[kind] == config.RepoFileRequired {
				v.By[kind] = levelWords(l.Ref)
				break
			}
		}
	}
	return v
}

// level is kind's level: recommended when none is set, and anything that
// isn't one of the three counts as required (fail closed).
func (v *repoFilesView) level(kind string) string {
	if l, ok := v.Levels[kind]; ok {
		return config.CleanRepoFile(l)
	}
	return config.RepoFileRecommended
}

// text is the step's detail for the row, and whether nothing is missing and
// everything could be checked (the step is then done).
func (v *repoFilesView) text(row setupcheck.Row) (string, bool) {
	if v == nil || row.Files == nil {
		return row.Detail, false
	}
	if v.Unread != "" {
		return strings.Join(append(slices.Clone(v.Refused), "Can't check: "+v.Unread+"."), " "), false
	}
	var required, recommended, vendor, whys []string
	for _, f := range row.Files.Kinds {
		lvl := v.level(f.Kind)
		if lvl == config.RepoFileOff {
			continue
		}
		switch f.Status {
		case setupcheck.FileMissing:
			label := repoFileLabelOf(f.Kind)
			if lvl == config.RepoFileRequired {
				by := v.By[f.Kind]
				if by == "" {
					by = "this repository's settings"
				}
				required = append(required, fmt.Sprintf("%s is required by %s.", label, by))
			}
			if f.Kind == "agents" && len(f.Vendor) > 0 {
				vendor = append(vendor, fmt.Sprintf("Only some agents read %s. Add AGENTS.md so every agent reads the same.", strings.Join(f.Vendor, ", ")))
			} else if lvl == config.RepoFileRecommended {
				recommended = append(recommended, label)
			}
		case setupcheck.FilePresent:
		default:
			why := f.Why
			if why == "" {
				why = "Mergepace couldn't read " + repoFileLabelOf(f.Kind) + " yet"
			}
			if !slices.Contains(whys, why) {
				whys = append(whys, why)
			}
		}
	}
	var out []string
	out = append(out, v.Refused...)
	out = append(out, required...)
	out = append(out, vendor...)
	if n := len(recommended); n > 0 {
		out = append(out, fmt.Sprintf("%s missing: %s.", plural(n, "recommended file", "recommended files"), strings.Join(recommended, ", ")))
	}
	if len(whys) > 0 {
		out = append(out, "Can't check: "+strings.Join(whys, "; ")+".")
	}
	if len(out) == 0 {
		return "✓ All the files agents and people rely on are here.", true
	}
	return strings.Join(out, " "), false
}

// SetupRepoFiles is the checker's files check (setupcheck.Runner.RepoFiles)
// for the git host adapter host and the launcher kinds' specs. The tree is
// the one Mergepace already keeps (none kept: can't check). gitignore reads
// the root .gitignore with the ETag of the last read, once per round (nil:
// can't check). ciRan says from the runs kept whether a push to branch, the
// default branch, started CI since a time (nil: can't check); while the
// default branch isn't known from the board Mergepace keeps, it isn't asked
// and the answer is can't check, rather than counting another branch.
func (s *Server) SetupRepoFiles(host integration.Spec, kinds []integration.Spec, gitignore func(ctx context.Context, repo, etag string) (setupcheck.GitignoreRead, error), ciRan func(ctx context.Context, repo, branch string, since time.Time) (ran, known bool)) func(ctx context.Context, repo string, round uint64) []repofiles.Result {
	rd := new(setupcheck.RepoFilesReader)
	s.repoFilesVendor = setupcheck.VendorFiles(kinds)
	return func(ctx context.Context, repo string, round uint64) []repofiles.Result {
		in := setupcheck.RepoFilesInput{
			Repo: repo, Round: round, Now: s.Now, Gitignore: gitignore,
			Tree: func(_ context.Context, repo string) (*codehost.Tree, bool) { return s.trees().Cached(repo) },
			Host: host, Kinds: kinds,
		}
		if ciRan != nil {
			in.CIRan = func(ctx context.Context, repo string, since time.Time) (bool, bool) {
				if s.Router == nil {
					return false, false
				}
				st, err := s.Router.Status(ctx, repo)
				if err != nil || st.DefaultBranch == "" {
					return false, false
				}
				return ciRan(ctx, repo, st.DefaultBranch, since)
			}
		}
		res := rd.RepoFiles(ctx, in)
		// A finding is an event: required files that are missing get the task
		// now, without a click (repofilestask.go).
		s.autoRepoFilesTask(ctx, repo, res)
		return res
	}
}
