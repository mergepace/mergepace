package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/mustread"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Rule-checked principles on the merge rules check (docs/design/projects,
// "Principles: rules that are checked": "Rule checks (no AI)" and "On the
// pull request"; #3491). Each principle in force that a rule checks and
// that isn't Advise is decided with principles.Evaluate from the head's
// changed files and added lines, read through the git host adapter
// (route.PatchSource) on the check's own path: no timer, and the check
// queue already makes one check per head per burst of events. Only the
// results are kept (principle id, result, why, file and line) per
// repository, pull request and head, with the version of the principles
// they were decided under: a restart or another server copy shows them
// without reading the head again, and a principle save (which queues the
// repository's checks) decides them again. The diff and the matched text
// are never kept, logged or shown: they are read for one decision and
// dropped.
//
// A failing Block-merge or Send-back principle makes the check a failure
// and keeps Mergepace from merging the head; Warn only adds its line.
// Under Watch only the check stays neutral and says what it would do.
//
// Reviewer-checked principles (#3470, reviewer.go's lines below) are
// answered in a verdict comment on the head, one line each next to the
// verdict line: "Principle repo:p2: Pass" or "Principle repo:p2: Fail:
// <reason>", or through approve_pr. Each check reads them from the
// reviews again, and they count only from the accounts whose reviews count
// for the merge (reviewAnswerers). What a check read is saved per head
// (PrincipleReviewStore, #5528), so Let it merge and the send back work
// from it after a restart or on another server copy, as they do from the
// rule checks' saved results. The rule and reviewer results show together,
// one line per principle; a principle checked both ways fails if either
// fails. A rule check that can't tell (principles.AskReviewer: "code without
// tests" in a language whose tests aren't known) hands that head's answer to
// the reviewer, as if the principle were checked both ways (askReviewer).

// PrincipleResultStore keeps the rule-checked principles' results per
// repository, pull request and head (store.DB).
type PrincipleResultStore interface {
	SavePrincipleResults(ctx context.Context, repo string, pr int, head, version string, results []store.PrincipleResult, at time.Time) error
	PrincipleResults(ctx context.Context, repo string, pr int, head string) (version string, results []store.PrincipleResult, ok bool, err error)
}

// PrincipleReviewStore keeps the reviewer-checked principles' answers per
// repository, pull request and head (store.DB, #5528). A
// PrincipleResultStore that is one too (KeepPrincipleResults) keeps them;
// without it, Let it merge and the send back see only the rule checks.
type PrincipleReviewStore interface {
	SavePrincipleReviewAnswers(ctx context.Context, repo string, pr int, head, version string, answers []store.PrincipleResult, at time.Time) error
	PrincipleReviewAnswers(ctx context.Context, repo string, pr int, head string) (version string, answers []store.PrincipleResult, ok bool, err error)
}

// reviewStore is the PrincipleReviewStore the principle results are kept
// in, or nil.
func (s *Server) reviewStore() PrincipleReviewStore {
	db, _ := s.principleStore().(PrincipleReviewStore)
	return db
}

// KeepPrincipleResults makes the merge check save its principle results in
// db and read them back before reading a head again. Without it (no
// database) each check decides them again; the head's added lines are
// then read again too (an unchanged page costs nothing, see
// github.Client.PullPatches).
func (s *Server) KeepPrincipleResults(db PrincipleResultStore) {
	q := s.queue()
	q.mu.Lock()
	q.principles = db
	q.mu.Unlock()
}

func (s *Server) principleStore() PrincipleResultStore {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.principles
}

// principleResult is one principle's result on a head.
type principleResult struct {
	Rule   agentrules.Rule
	Result principles.Result
	// Reviewer: Result is a review's answer (its reason is outside text,
	// already shown as such by reviewerWhy).
	Reviewer bool
	// WaivedBy: Result is waivedOutcome, and this is who let the head
	// merge (applyWaivers).
	WaivedBy string
	// MustRead: the line is a must-read reference's (mustReadLines),
	// not a principle's.
	MustRead *mustReadLine
}

// principleReport is the rule-checked principles' results on a head.
type principleReport struct {
	Lines []principleResult
	// Unread: the principles in force couldn't be read just now, so
	// nothing is decided and the head doesn't merge (fail closed).
	Unread bool
	// Public: the repository is (or may be) public, so organization and
	// project principles show only as a count.
	Public bool
	// Starts: Mergepace starts the reviewer a waiting line needs (#1520).
	Starts bool
}

// blocking is the failing lines whose principle is Block merge or Send
// back.
func (p principleReport) blocking() []principleResult {
	var out []principleResult
	for _, l := range p.Lines {
		if l.Result.Outcome == principles.Fail && agentrules.Strictness(l.Rule.WhenFails) >= agentrules.Strictness(agentrules.BlockMerge) {
			out = append(out, l)
		}
	}
	return out
}

// waiting is the lines still waiting for a review whose principle is
// Block merge or Send back: they need an answer before the head merges.
func (p principleReport) waiting() []principleResult {
	var out []principleResult
	for _, l := range p.Lines {
		if l.Result.Outcome == waitingForReview && agentrules.Strictness(l.Rule.WhenFails) >= agentrules.Strictness(agentrules.BlockMerge) {
			out = append(out, l)
		}
	}
	return out
}

// holds is whether the report keeps the head from merging.
func (p principleReport) holds() bool {
	return p.Unread || len(p.blocking()) > 0 || len(p.waiting()) > 0
}

// ruleChecked is the principles of rules a rule check decides and whose
// failure shows: rule or both (or a way of checking that can't be read),
// and not Advise.
func ruleChecked(rules []agentrules.Rule) []agentrules.Rule {
	var out []agentrules.Rule
	for _, r := range rules {
		if r.IsPrinciple() && r.RuleChecked() && agentrules.Strictness(r.WhenFails) > agentrules.Strictness(agentrules.Advise) {
			out = append(out, r)
		}
	}
	return out
}

// principlesKey is the version of the rule checks of rules: the saved
// results are used only while it is the same. What happens when a
// principle fails isn't in it: that changes no result. The task's Paths
// and the code and test patterns found on the default branch are read
// with the head (design: read when the head or the principles change);
// results decided while either couldn't be read aren't saved.
func principlesKey(rules []agentrules.Rule) string {
	type one struct {
		ID    string            `json:"id"`
		By    string            `json:"by"`
		Check *principles.Check `json:"check"`
	}
	list := make([]one, len(rules))
	for i, r := range rules {
		list[i] = one{ID: r.ID, By: r.CheckedBy}
		if c, ok := r.RuleCheck(); ok {
			list[i].Check = &c
		}
	}
	v := 1
	if hasKind(rules, principles.CodeWithoutTests) {
		v = 2 // 1 passed a language it didn't know (#1515): decide those again
	}
	b, _ := json.Marshal(struct {
		V     int   `json:"v"`
		Rules []one `json:"rules"`
	}{v, list})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// checkPrinciples decides the principles in force for ans's head that
// aren't Advise: the rule-checked ones from the results saved for it under
// the same principles, or else read from the head's changes and saved; the
// reviewer-checked ones from the counting verdict comments on the head
// (reviewerResults). An error is a read that failed: the check isn't
// posted and is tried again (nothing merges meanwhile), and can_merge
// doesn't allow the merge.
func (s *Server) checkPrinciples(ctx context.Context, ans mergeAnswer) (principleReport, error) {
	rep, err := checkPrinciplesOnly(ctx, s, ans)
	if err != nil || rep.Unread {
		return rep, err
	}
	// The must-read lines (mustReadLines) join the principles' and go
	// through the same code: what holds, Send back, Let it merge.
	lines, unread, err := mustReadLines(ctx, s, ans)
	if err != nil {
		return principleReport{}, err
	}
	rep.Lines = append(rep.Lines, lines...)
	s.applyWaivers(ctx, ans.Repo, ans.PR, ans.Head, &rep)
	keepMustRead(s, ans.Repo, ans.PR, ans.Head, rep, unread)
	return rep, nil
}

// checkPrinciplesOnly is checkPrinciples without the must-read lines and
// the waivers.
func checkPrinciplesOnly(ctx context.Context, s *Server, ans mergeAnswer) (principleReport, error) {
	rp := s.allRulesFor(ctx, ans.Repo)
	if rp.held() {
		return principleReport{Unread: true}, nil
	}
	shown := shownPrinciples(rp.Rules)
	if len(shown) == 0 {
		return principleReport{}, nil
	}
	public := s.principlesPublic(ctx, ans.Repo, shown)
	byRule, err := s.checkRulePrinciples(ctx, ans, ruleChecked(rp.Rules), public)
	if err != nil {
		return principleReport{}, err
	}
	shown = askReviewer(shown, byRule.Lines)
	byReviewer, err := s.reviewerResults(ctx, ans, reviewerChecked(shown), public)
	if err != nil {
		return principleReport{}, err
	}
	s.saveReviewAnswers(ctx, ans, reviewerChecked(shown), byReviewer)
	rep := principleReport{Public: public, Lines: make([]principleResult, len(shown))}
	for i, r := range shown {
		res, reviewer := joinResults(r, byRule.Lines, byReviewer)
		rep.Lines[i] = principleResult{Rule: r, Result: res, Reviewer: reviewer}
	}
	return rep, nil
}

// checkRulePrinciples decides rules, the rule-checked principles, as
// checkPrinciples says.
func (s *Server) checkRulePrinciples(ctx context.Context, ans mergeAnswer, rules []agentrules.Rule, public bool) (principleReport, error) {
	if len(rules) == 0 {
		return principleReport{}, nil
	}
	rep := principleReport{Public: public}
	version := principlesKey(rules)
	// The results under code_without_tests hold only while the code and
	// test patterns in force are the same (a newly found code pattern
	// applies at once, an accepted test pattern counts from then on).
	needPatterns := hasKind(rules, principles.CodeWithoutTests)
	lookup := true
	if needPatterns {
		pats, ok := s.savedPatterns(ctx, ans.Repo)
		lookup = ok
		version = withPatterns(version, pats)
	}
	db := s.principleStore()
	if db != nil && lookup {
		v, saved, ok, err := db.PrincipleResults(ctx, ans.Repo, ans.PR, ans.Head)
		if err != nil {
			s.Log.Debug("merge check: couldn't read the saved principle results; deciding them again", "repo", ans.Repo, "pr", ans.PR, "err", err)
		} else if ok && v == version && len(saved) == len(rules) {
			if lines, ok := savedLines(rules, saved); ok {
				rep.Lines = lines
				return rep, nil
			}
		}
	}
	in, keep, err := s.principleInput(ctx, ans, rules)
	if err != nil {
		return principleReport{}, err
	}
	if in.patterns != nil {
		version = withPatterns(principlesKey(rules), *in.patterns)
	}
	rep.Lines = make([]principleResult, len(rules))
	kept := make([]store.PrincipleResult, len(rules))
	for i, r := range rules {
		res := evaluatePrinciple(r, in)
		rep.Lines[i] = principleResult{Rule: r, Result: res}
		kept[i] = store.PrincipleResult{ID: r.ID, Result: string(res.Outcome), Reason: res.Reason, File: res.File, Line: res.Line}
	}
	if db != nil && keep {
		if err := db.SavePrincipleResults(ctx, ans.Repo, ans.PR, ans.Head, version, kept, s.Now()); err != nil {
			s.Log.Debug("merge check: couldn't save the principle results; they are decided again next time", "repo", ans.Repo, "pr", ans.PR, "err", err)
		}
	}
	return rep, nil
}

// principleIn is what the principles of one head are decided from, with
// what couldn't be read for some checks only.
type principleIn struct {
	principles.Input
	// linesUnknown: not every file's line counts were read (more files
	// than the added lines are read for), so max_lines fails closed.
	linesUnknown bool
	// foundUnread: the code and test patterns in force aren't known (the
	// default branch's files couldn't be read and none are saved, or the
	// saved ones couldn't be read and none were read here before), so
	// code_without_tests fails closed.
	foundUnread bool
	// patterns: the code and test patterns in force that In.Found holds,
	// with the test patterns waiting for an admin; nil when no principle
	// needs them or they aren't known.
	patterns *principles.Patterns
}

// evaluatePrinciple decides rule r from in. A principle whose check is
// missing or can't be read fails (fail closed).
func evaluatePrinciple(r agentrules.Rule, in principleIn) principles.Result {
	c, ok := r.RuleCheck()
	if !ok {
		return principles.Result{Outcome: principles.Fail, Reason: "It has no rule check to decide it: add one on Knowledge, or check it by the reviewer"}
	}
	input := in.Input
	switch {
	case c.Kind == principles.MaxLines && in.linesUnknown:
		input.Incomplete = true
	case c.Kind == principles.CodeWithoutTests && in.foundUnread:
		return principles.Result{Outcome: principles.Fail, Reason: "The repository's files couldn't be read to find its code and test files just now"}
	}
	res := principles.Evaluate(c, input)
	if c.Kind == principles.CodeWithoutTests && res.Outcome == principles.Fail && in.patterns != nil {
		res.Reason += waitingNote(in.Files, in.patterns.Waiting)
	}
	return res
}

// waitingNote says why a changed file that looks like a test didn't count:
// it matches a newly found test pattern an admin hasn't accepted yet
// (#3677). "" when no changed file does.
func waitingNote(files []principles.File, waiting []string) string {
	for _, f := range files {
		for _, w := range waiting {
			if match.Glob(w, f.Path) {
				return fmt.Sprintf(" (%s is a new kind of test file, %s, that counts once an admin accepts it)", f.Path, w)
			}
		}
	}
	return ""
}

// hasKind is whether one of rules is checked by a rule of kind k.
func hasKind(rules []agentrules.Rule, k principles.Kind) bool {
	for _, r := range rules {
		if c, ok := r.RuleCheck(); ok && c.Kind == k {
			return true
		}
	}
	return false
}

// principleInput reads what rules need about ans's head: the changed files
// with their line counts and added lines, and, only when a principle
// needs them, the task's Paths (outside_paths) and the code and test
// patterns found on the default branch (code_without_tests). keep is false
// when something was missing just now that may be there next time, so the
// results aren't saved.
func (s *Server) principleInput(ctx context.Context, ans mergeAnswer, rules []agentrules.Rule) (principleIn, bool, error) {
	ctx = integration.WithCaller(ctx, "merge check")
	owner, name, _ := strings.Cut(ans.Repo, "/")
	patches, err := pullReads(s, ans.Repo).PullPatches(ctx, owner, name, ans.PR)
	if err != nil {
		return principleIn{}, false, err
	}
	var in principleIn
	seen := map[string]bool{}
	add := func(f principles.File) {
		if f.Path != "" && !seen[f.Path] {
			seen[f.Path] = true
			in.Files = append(in.Files, f)
		}
	}
	for _, f := range patches.Files {
		pf := principles.File{Path: f.Path, Additions: f.Additions, Deletions: f.Deletions, CutOff: f.Cut, Added: make([]principles.Line, len(f.Added))}
		for i, l := range f.Added {
			pf.Added[i] = principles.Line{N: l.Line, Text: l.Text}
		}
		add(pf)
		add(principles.File{Path: f.Previous}) // a rename changes its old name too
	}
	if !patches.Complete {
		// More files than the added lines are read for: the rest come
		// from the file list, without their lines (adds_pattern and
		// max_lines fail closed on them).
		list, entries, err := pullReads(s, ans.Repo).PullFileList(ctx, owner, name, ans.PR)
		if err != nil {
			return principleIn{}, false, err
		}
		for _, p := range list {
			add(principles.File{Path: p, CutOff: true})
		}
		in.linesUnknown = true
		in.Incomplete = entries >= pullFileListMost
	}
	keep := true
	var needTask, needFound bool
	for _, r := range rules {
		if c, ok := r.RuleCheck(); ok {
			needTask = needTask || c.Kind == principles.OutsidePaths
			needFound = needFound || c.Kind == principles.CodeWithoutTests
		}
	}
	if needTask {
		pr, err := pullReads(s, ans.Repo).GetPull(ctx, owner, name, ans.PR)
		if err != nil {
			return principleIn{}, false, err
		}
		in.Task, in.TaskPathsUnread = outsideTask(ctx, s, ans.Repo, pr, ans.byAgent || claimedPull(ctx, s, ans.Repo, pr))
		if in.Task != "" && !in.TaskPathsUnread {
			in.TaskPaths, keep = s.taskPathsNow(ctx, ans.Repo, in.Task)
			in.TaskPathsUnread, in.NoTaskPaths = !keep, keep && len(in.TaskPaths) == 0
		}
		keep = !in.TaskPathsUnread
	}
	if needFound {
		t, ok := s.cachedRiskyTree(ctx, ans.Repo)
		var files []string
		read := ok && t != nil
		whole := false
		if read {
			files, whole = t.Files, t.Complete && len(t.Files) == t.AllFiles
		}
		pats, known, sure := s.patternsInForce(ctx, ans.Repo, files, read, whole)
		if !known {
			in.foundUnread, keep = true, false
		} else {
			in.Found, in.patterns = pats.Pairs(), &pats
			keep = keep && sure
		}
	}
	return in, keep, nil
}

// pullFileListMost is the most file entries the code host lists for a
// pull request: a list that long may be cut short.
const pullFileListMost = 3000

// principlesPublic is whether repo may be public, read only when rules
// hold a principle from an organization or a project (the only ones a
// public repository shows as a count). Unread counts as public.
func (s *Server) principlesPublic(ctx context.Context, repo string, rules []agentrules.Rule) bool {
	hidden := false
	for _, r := range rules {
		hidden = hidden || countedOnly(r.From)
	}
	if !hidden {
		return false
	}
	return !isPrivate(integration.WithCaller(ctx, "merge check"), s, repo)
}

// isPrivate reports whether repo is private, as kept or read now. One that
// can't be read is not: whatever a public repository keeps back stays back.
func isPrivate(ctx context.Context, s *Server, repo string) bool {
	if private, ok := s.knownPrivate(repo); ok {
		return private
	}
	owner, name, _ := strings.Cut(repo, "/")
	got, err := pullReads(s, repo).GetRepo(ctx, owner, name)
	if err != nil {
		return false
	}
	s.keepRepoFacts(repo, got.Private, got.Owner.ID)
	return got.Private
}

// repoVisibility is whether a repository is private, its owner's account
// ID when the answer said it (0 when it didn't), and when that was learned;
// saved is when the answer was last sent to the database (visibleDB).
type repoVisibility struct {
	private bool
	ownerID int64
	at      time.Time
	saved   time.Time
}

const (
	// visibilityTTL is the longest a kept answer is used: a backstop for a
	// missed webhook (events first, see AGENTS.md).
	visibilityTTL = 6 * time.Hour
	// visibilityMost bounds the kept answers.
	visibilityMost = 5000
)

// knownPrivate is the kept answer for repo, if there is a fresh one.
func (s *Server) knownPrivate(repo string) (private, ok bool) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	v, found := q.visible[strings.ToLower(repo)]
	if !found || s.Now().Sub(v.at) >= visibilityTTL {
		return false, false
	}
	return v.private, true
}

// keepVisibility keeps whether repo is private: from a read, or from a
// webhook that says it.
func (s *Server) keepVisibility(repo string, private bool) { s.keepRepoFacts(repo, private, 0) }

// keepRepoFacts keeps whether repo is private and its owner's account ID
// (0: not known), from a read of the repository. The answer is saved in
// the database too, for what pages say (saveVisibility), unless the same
// one was saved in the last visibilitySaveAgain.
func (s *Server) keepRepoFacts(repo string, private bool, ownerID int64) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.visible == nil {
		q.visible = map[string]repoVisibility{}
	}
	key := strings.ToLower(repo)
	now := s.Now()
	prev, have := q.visible[key]
	if !have && len(q.visible) >= visibilityMost {
		for k, v := range q.visible {
			if now.Sub(v.at) >= visibilityTTL {
				delete(q.visible, k)
			}
		}
		if len(q.visible) >= visibilityMost {
			for k := range q.visible { // still full: drop one
				delete(q.visible, k)
				break
			}
		}
	}
	v := repoVisibility{private: private, ownerID: ownerID, at: now, saved: prev.saved}
	if q.visibleDB != nil && (!have || prev.private != private || prev.saved.IsZero() || now.Sub(prev.saved) >= visibilitySaveAgain) {
		v.saved = now
		saveVisibility(s, q.visibleDB, repo, private, now)
	}
	q.visible[key] = v
}

// VisibilityStore saves whether each repository is private, with when it
// was learned, so what pages say about it is the same after a restart and
// on every server copy (#1756). Only pages read it: every check that
// decides who gets a private file or a rule asks as before (isPrivate,
// readVisibility). *store.DB is one.
type VisibilityStore interface {
	// SaveRepoVisibility keeps one answer; an older one never replaces a
	// newer one.
	SaveRepoVisibility(ctx context.Context, repo string, private bool, at time.Time) error
	// SavedPrivate is the saved answers of repos (lower-case names), in
	// one read; one never saved isn't in it.
	SavedPrivate(ctx context.Context, repos []string) (map[string]store.RepoVisibility, error)
	// ForgetRepoVisibility deletes the saved answers of repos.
	ForgetRepoVisibility(ctx context.Context, repos []string) error
}

// KeepVisibility has s save each answer of whether a repository is
// private in db (#1756). Set before the server starts.
func KeepVisibility(s *Server, db VisibilityStore) {
	q := s.queue()
	q.mu.Lock()
	q.visibleDB = db
	q.mu.Unlock()
}

// visibilityStore is the store KeepVisibility set, or nil.
func visibilityStore(s *Server) VisibilityStore {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.visibleDB
}

// visibilitySaveAgain is how long an unchanged answer goes before it is
// saved again with its new time.
const visibilitySaveAgain = time.Hour

// visibilitySaveWait bounds one save of an answer.
const visibilitySaveWait = 10 * time.Second

// saveVisibility saves, in the background, that repo is private (or not),
// as learned at at. A failed save is logged: the page counts from what was
// saved before, and the next answer saves again.
func saveVisibility(s *Server, db VisibilityStore, repo string, private bool, at time.Time) {
	if db == nil {
		return
	}
	s.goBackground("save visibility", func() {
		ctx, cancel := context.WithTimeout(context.Background(), visibilitySaveWait)
		defer cancel()
		if err := db.SaveRepoVisibility(ctx, repo, private, at); err != nil && s.Log != nil {
			s.Log.Warn("couldn't save whether a repository is private", "repo", repo, "err", err)
		}
	})
}

// forgetSavedVisibility deletes the saved answers of repos: deleted from
// the code host, or the app removed from them. A failed delete is logged:
// only a repository still listed is counted, so a row left behind changes
// no count.
func forgetSavedVisibility(ctx context.Context, s *Server, repos []string) {
	db := visibilityStore(s)
	if db == nil || len(repos) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, visibilitySaveWait)
	defer cancel()
	if err := db.ForgetRepoVisibility(ctx, repos); err != nil && s.Log != nil {
		s.Log.Warn("couldn't delete whether repositories are private", "repos", len(repos), "err", err)
	}
}

// publicCount is how many of repos may be public, for what a page says
// ("Who gets it?"): from the saved answers, read in one query, or the one
// kept here when it is newer (a save on its way). One never learned counts
// as public (fail closed). No read of the code host.
func publicCount(ctx context.Context, s *Server, repos []string) int {
	var saved map[string]store.RepoVisibility
	if db := visibilityStore(s); db != nil && len(repos) > 0 {
		got, err := db.SavedPrivate(ctx, repos)
		if err == nil {
			saved = got
		} else if s.Log != nil {
			s.Log.Warn("couldn't read whether repositories are private", "repos", len(repos), "err", err)
		}
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, repo := range repos {
		key := strings.ToLower(repo)
		sv, ok := saved[key]
		if kept, have := q.visible[key]; have && (!ok || kept.at.After(sv.At)) {
			sv, ok = store.RepoVisibility{Private: kept.private, At: kept.at}, true
		}
		if !ok || !sv.Private {
			n++
		}
	}
	return n
}

// forgetVisibility drops the kept answer for repo, so the next check
// reads it again.
func (s *Server) forgetVisibility(repo string) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.visible, strings.ToLower(repo))
}

// countedOnly is whether a principle from f shows only as a count on a
// public repository: an organization's or a project's.
func countedOnly(f agentrules.From) bool {
	return f.Level == agentrules.LevelOrganization || f.Level == agentrules.LevelProject
}

// principleText is the check's lines for rep, one per principle (or per
// level shown as a count): "✓ Tests with code", "⚠ Small pull requests:
// 812 lines (most 400)", "✗ No outside calls: `net/http` added in
// internal/web/foo.go:12". "" when there are none.
func principleText(rep principleReport) string {
	if rep.Unread {
		return "**Rules for agents:** couldn't be read, so Mergepace doesn't merge this yet. It checks again soon."
	}
	var parts []string
	if lines := principleLines(rep); len(lines) > 0 {
		parts = append(parts, "**Principles:**\n- "+strings.Join(lines, "\n- "))
	}
	if t := mustReadText(rep); t != "" {
		parts = append(parts, t)
	}
	return strings.Join(parts, "\n\n")
}

// principleLines is principleText's lines, without the heading.
func principleLines(rep principleReport) []string {
	if len(rep.Lines) == 0 {
		return nil
	}
	type count struct{ n, pass, fail, wait int }
	counts := map[string]*count{}
	var order []string // lines, and the keys of the counted levels in place
	for _, l := range rep.Lines {
		if l.MustRead != nil {
			continue // mustReadText's
		}
		if rep.Public && countedOnly(l.Rule.From) {
			key := "\x00" + l.Rule.From.Level + "\x00" + l.Rule.From.Name
			c := counts[key]
			if c == nil {
				c = &count{}
				counts[key] = c
				order = append(order, key)
			}
			c.n++
			switch l.Result.Outcome {
			case principles.Fail:
				c.fail++
			case waitingForReview:
				c.wait++
			default:
				c.pass++
			}
			continue
		}
		order = append(order, principleLineText(l))
	}
	out := make([]string, 0, len(order))
	for _, line := range order {
		if c := counts[line]; c != nil {
			parts := strings.SplitN(line, "\x00", 3)
			from := parts[1] + " " + parts[2]
			if parts[1] == agentrules.LevelOrganization {
				from = "the workspace"
			}
			line = fmt.Sprintf("%s from %s: %d %s, %d %s", plural(c.n, "principle", "principles"), from,
				c.pass, oneOr(c.pass == 1, "passes", "pass"), c.fail, oneOr(c.fail == 1, "fails", "fail"))
			if c.wait > 0 {
				line += fmt.Sprintf(", %d %s for review", c.wait, oneOr(c.wait == 1, "waits", "wait"))
			}
		}
		out = append(out, line)
	}
	return out
}

func oneOr(one bool, a, b string) string {
	if one {
		return a
	}
	return b
}

// principleLineText is one principle's line. Its reason never holds an
// added line's text (principles.Result); an added pattern shows the
// principle's own plain text, which is what matched.
func principleLineText(l principleResult) string {
	title := l.Rule.Title
	r := l.Result
	switch {
	case r.Outcome == principles.NotTouched:
		return "✓ " + title + ": not touched"
	case r.Outcome == waitingForReview && r.Reason != "":
		return "… " + title + ": " + r.Reason
	case r.Outcome == waitingForReview:
		return "… " + title + ": waiting for review"
	case r.Outcome == waivedOutcome:
		return "⚠ " + title + ": let merge on this commit by " + cmpName(l.WaivedBy, "an admin") + " (a newer commit is checked again)"
	case r.Outcome != principles.Fail:
		return "✓ " + title
	}
	mark := "⚠"
	if agentrules.Strictness(l.Rule.WhenFails) >= agentrules.Strictness(agentrules.BlockMerge) {
		mark = "✗"
	}
	why := r.Reason
	if l.Reviewer {
		return mark + " " + title + ": " + why // already shown as outside text (reviewerWhy)
	}
	if c, ok := l.Rule.RuleCheck(); ok && c.Kind == principles.AddsPattern && !c.Regexp && r.File != "" && r.Line > 0 && plainCode(c.Pattern) {
		why = fmt.Sprintf("`%s` added in %s:%d", c.Pattern, r.File, r.Line)
	}
	return mark + " " + title + ": " + why
}

// plainCode is whether s shows as it is inside a code span: no backtick,
// line break or other control character.
func plainCode(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r == '`' || unicode.IsControl(r) }) < 0
}

// applyPrinciples puts rep on the check (checkmsg.ApplyPrinciples) and
// keeps Mergepace from merging a head rep holds (ans.Allowed). Watch only
// is applied after, by the caller.
func applyPrinciples(d *checkDraft, ans *mergeAnswer, rep principleReport) {
	p := checkmsg.Principles{Holds: rep.holds(), Unread: rep.Unread, Text: principleText(rep), ReviewerStarts: rep.Starts}
	if p.Text != "" && p.Holds {
		ans.Allowed, ans.MergeWith = false, ""
	}
	named := func(rs []principleResult) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			if r.MustRead != nil || !(rep.Public && countedOnly(r.Rule.From)) {
				out[i] = r.Rule.Title // the public check doesn't name a counted-only principle
			}
		}
		return out
	}
	p.Failing, p.Waiting = named(rep.blocking()), named(rep.waiting())
	failed := d.Check.Conclusion == "failure"
	checkmsg.ApplyPrinciples(&d.Check, p)
	if !failed && p.Holds {
		mustReadWords(&d.Check.Message, rep.blocking())
	}
}

// principleSig is a short hash of rep's lines, for the check's signature:
// a change in them posts the check again.
func principleSig(rep principleReport) string {
	text := principleText(rep)
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// waitingForReview is a reviewer-checked principle's result while no
// counting review on the head answers it: it shows "waiting for review",
// and a Block-merge or Send-back one keeps the head from merging.
const waitingForReview principles.Outcome = "waiting_for_review"

// shownPrinciples is the principles of rules that are checked (by a rule,
// the reviewer or both) and aren't Advise, in order: one line each.
func shownPrinciples(rules []agentrules.Rule) []agentrules.Rule {
	var out []agentrules.Rule
	for _, r := range rules {
		if r.IsPrinciple() && (r.RuleChecked() || r.ReviewerChecked()) && agentrules.Strictness(r.WhenFails) > agentrules.Strictness(agentrules.Advise) {
			out = append(out, r)
		}
	}
	return out
}

// reviewerChecked is the principles of rules the reviewer checks (reviewer
// or both, or a way of checking that can't be read) and whose failure
// shows (not Advise).
func reviewerChecked(rules []agentrules.Rule) []agentrules.Rule {
	var out []agentrules.Rule
	for _, r := range rules {
		if r.IsPrinciple() && r.ReviewerChecked() && agentrules.Strictness(r.WhenFails) > agentrules.Strictness(agentrules.Advise) {
			out = append(out, r)
		}
	}
	return out
}

// askReviewer is rules with each one whose rule check couldn't tell
// (principles.AskReviewer in byRule) checked by the reviewer too, on that
// head. The check has already picked it for the files it looks at, a
// renamed one's old name included, so the reviewer is asked whatever files
// the decision lists.
func askReviewer(rules []agentrules.Rule, byRule []principleResult) []agentrules.Rule {
	ask := map[string]bool{}
	for _, l := range byRule {
		if l.Result.Outcome == principles.AskReviewer {
			ask[l.Rule.ID] = true
		}
	}
	if len(ask) == 0 {
		return rules
	}
	out := slices.Clone(rules)
	for i, r := range out {
		if ask[r.ID] {
			out[i].CheckedBy = agentrules.ByBoth
			out[i].Principle.AppliesTo, out[i].ExceptIn = nil, nil
		}
	}
	return out
}

// joinResults is principle r's result from its rule check (in byRule, by
// id) and its reviewer answer (byReviewer), when it has each: it fails if
// either fails (the rule's reason first), waits while the review is
// missing, is not touched when neither looked at a changed file, and
// passes otherwise. A rule check that couldn't tell leaves it to the review
// alone, and says why while that is missing. reviewer says the result's reason is a review's.
func joinResults(r agentrules.Rule, byRule []principleResult, byReviewer map[string]principles.Result) (principles.Result, bool) {
	var rule, review *principles.Result
	if r.RuleChecked() {
		missing := principles.Result{Outcome: principles.Fail, Reason: "Its rule check wasn't decided"}
		rule = &missing
		for i := range byRule {
			if byRule[i].Rule.ID == r.ID {
				rule = &byRule[i].Result
				break
			}
		}
	}
	if r.ReviewerChecked() {
		got, ok := byReviewer[r.ID]
		if !ok {
			got = principles.Result{Outcome: waitingForReview}
		}
		review = &got
	}
	switch {
	case rule != nil && rule.Outcome == principles.Fail:
		return *rule, false
	case rule != nil && rule.Outcome == principles.AskReviewer:
		if review == nil || review.Outcome != principles.Pass && review.Outcome != principles.Fail {
			return principles.Result{Outcome: waitingForReview, Reason: rule.Reason}, false
		}
		return *review, true
	case review != nil && review.Outcome == principles.Fail:
		return *review, true
	case review != nil && review.Outcome == waitingForReview:
		return *review, true
	case rule != nil && rule.Outcome != principles.NotTouched:
		return *rule, false
	case review != nil && review.Outcome != principles.NotTouched:
		return *review, true
	case rule != nil:
		return *rule, false
	default:
		return *review, true
	}
}

// reviewAnswerers is who may answer principles in a verdict comment on a
// head (#3470), from the merge decision (prFactsWith): the accounts whose
// verdict comments count there. Never changed once made: kept decisions
// share it.
type reviewAnswerers struct {
	// excluded: lowercased logins left out (the pull request's author,
	// whoever made any of its commits, the agent accounts, and with
	// review.other_person on, who built it).
	excluded map[string]bool
	// ids: account IDs left out, the same people by ID.
	ids map[int64]bool
	// tooMany: GitHub didn't list every commit, so not everyone who made
	// one is known: nobody counts (fail closed).
	tooMany bool
	// base: when the base branch changed, if the decision read it.
	base *baseChangesRead
	// built: who built the pull request under review.other_person
	// (prBuildersOf), nil with it off: approvals through Mergepace from
	// them don't count, so their principle answers don't either (#3723).
	built *builders
}

// readPrincipleLine reads one line of a review: "Principle <id>: Pass" or
// "Principle <id>: Fail: <reason>" (or "Fail" alone). ok is false for any
// other line.
func readPrincipleLine(t string) (id string, res principles.Result, ok bool) {
	rest, found := strings.CutPrefix(t, "Principle ")
	if !found {
		return "", principles.Result{}, false
	}
	id, verdict, found := strings.Cut(rest, ": ")
	if !found || id == "" || strings.ContainsAny(id, " \t") {
		return "", principles.Result{}, false
	}
	switch {
	case verdict == "Pass":
		return id, principles.Result{Outcome: principles.Pass}, true
	case verdict == "Fail":
		return id, principles.Result{Outcome: principles.Fail}, true
	}
	if reason, found := strings.CutPrefix(verdict, "Fail: "); found {
		return id, principles.Result{Outcome: principles.Fail, Reason: strings.TrimSpace(reason)}, true
	}
	return "", principles.Result{}, false
}

// commentAnswers is the principle lines of body (as hasLine reads lines:
// outside code blocks and HTML comments) for the ids in may, by id. Two
// lines for one id: a Fail wins.
func commentAnswers(body string, may map[string]bool) map[string]principles.Result {
	out := map[string]principles.Result{}
	hasLineWhere(body, func(t string) bool {
		id, res, ok := readPrincipleLine(t)
		if !ok || !may[id] {
			return false
		}
		if had, seen := out[id]; !seen || had.Outcome != principles.Fail {
			out[id] = res
		}
		return false // every line
	})
	return out
}

// isVerdictOn reports whether body is a verdict on head, as the merge
// decision reads one: the exact "Review on <head>: Approve" line, or a
// request for changes (asksChanges).
func isVerdictOn(body, head string) bool {
	return hasLine(body, "Review on "+head+": Approve") || asksChanges(body, head, false)
}

// reviewerWhy is how a review's answer shows: who answered, and its reason
// as outside text (one line, at most 200 characters, in a code span so it
// is shown and never read as links, mentions or markup).
func reviewerWhy(login, reason string) string {
	who := "the review by " + login
	if strings.HasSuffix(strings.ToLower(login), "[bot]") || !plainLogin(login) {
		who = "a review"
	}
	reason = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r == '`' {
			return '\''
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, reason)), " ")
	if r := []rune(reason); len(r) > 200 {
		reason = string(r[:199]) + "…"
	}
	if reason == "" {
		return who + " fails it"
	}
	return who + " fails it: `" + reason + "`"
}

// plainLogin is whether login looks like a code host login: letters,
// digits and dashes (and a [bot] suffix), so it can be shown as it is.
func plainLogin(login string) bool {
	login = strings.TrimSuffix(login, "[bot]")
	if login == "" || len(login) > 100 {
		return false
	}
	for _, r := range login {
		if !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// reviewerTouched says which of rules the reviewer is asked about on ans's
// head: those whose applies to (every file when empty) matches a changed
// file outside its except in. When the decision's file list isn't whole
// (or wasn't kept), every one is (fail closed).
func reviewerTouched(ans mergeAnswer, rules []agentrules.Rule) map[string]bool {
	out := map[string]bool{}
	whole := ans.hasFacts && !ans.cut && !ans.facts.Partial
	for _, r := range rules {
		if !whole {
			out[r.ID] = true
			continue
		}
		if ruleTouches(r.Principle, ans.facts.Files) {
			out[r.ID] = true
		}
	}
	return out
}

// ruleTouches says whether principle p looks at one of files: applies to
// (every file when empty) matches it and except in doesn't.
func ruleTouches(p agentrules.Principle, files []string) bool {
	return slices.ContainsFunc(files, func(f string) bool {
		return (len(p.AppliesTo) == 0 || principleGlob(p.AppliesTo, f, true)) && !principleGlob(p.ExceptIn, f, false)
	})
}

// lastMerged is how many merged pull requests a rule's panel counts on.
const lastMerged = 20

// lastMergedFiles is the files each of repo's last merged pull requests
// changed, as saved when they merged: nothing is read from the code host.
// None where that isn't kept or can't be read.
func lastMergedFiles(ctx context.Context, s *Server, repo string) [][]string {
	if s.MergedFiles == nil {
		return nil
	}
	merges, err := s.MergedFiles.MergedFiles(ctx, repo)
	if err != nil {
		s.Log.Debug("knowledge: couldn't read the last merges' files", "repo", repo, "err", err)
		return nil
	}
	var out [][]string
	for _, m := range merges[:min(len(merges), lastMerged)] {
		out = append(out, m.Files)
	}
	return out
}

// principleGlob reports whether path matches one of pats, ignoring case
// when fold (applies to: matching more is stricter) and exactly otherwise
// (except in: matching less is stricter), as the rule checks match them.
func principleGlob(pats []string, path string, fold bool) bool {
	if !fold {
		return match.Any(pats, path)
	}
	p := strings.ToLower(path)
	for _, pat := range pats {
		if match.Glob(strings.ToLower(pat), p) {
			return true
		}
	}
	return false
}

// reviewerResults is each reviewer-checked principle's answer on ans's
// head, by id (design: "Reviewer checks"). A principle whose applies to
// touches no changed file is not touched. Two kinds of review answer:
//   - verdict comments on the head that count (reviewAnswerers: unedited,
//     not an outsider, nobody the merge decision leaves out, write access,
//     written after the base branch last changed); on a public repository
//     a comment's lines for organization and project principles are
//     ignored;
//   - approvals through Mergepace on the head that count, as the merge
//     decision counts them (approvalAnswers, #3723), with the answers sent
//     through approve_pr: they may answer every principle, organization
//     and project ones on a public repository included.
//
// Until a counting review answers one of them, they wait for review; once
// one does, each it could have answered and didn't fails, and any counting
// Fail fails the principle. An error is a read that failed (nothing merges
// meanwhile).
func (s *Server) reviewerResults(ctx context.Context, ans mergeAnswer, rules []agentrules.Rule, public bool) (map[string]principles.Result, error) {
	out := map[string]principles.Result{}
	if len(rules) == 0 {
		return out, nil
	}
	touched := reviewerTouched(ans, rules)
	asked := map[string]bool{} // what an approval through Mergepace may answer
	may := map[string]bool{}   // what a comment may answer
	for _, r := range rules {
		if !touched[r.ID] {
			out[r.ID] = principles.Result{Outcome: principles.NotTouched, Reason: "Changes none of the files it looks at"}
			continue
		}
		asked[r.ID] = true
		if !(public && countedOnly(r.From)) {
			may[r.ID] = true
		}
	}
	if len(asked) == 0 || ans.answerers == nil || ans.Head == "" {
		return out, nil
	}
	ctx = integration.WithCaller(ctx, "merge check")
	reviews, err := s.approvalAnswers(ctx, ans, asked)
	if err != nil {
		return nil, err
	}
	if len(may) > 0 && !ans.answerers.tooMany {
		more, err := s.commentAnswerReviews(ctx, ans, may)
		if err != nil {
			return nil, err
		}
		reviews = append(reviews, more...)
	}
	for id := range asked {
		var got *principles.Result
		for _, rv := range reviews {
			if !rv.scope[id] {
				continue // a comment can't answer it here: says nothing of it
			}
			a, answered := rv.answers[id]
			switch {
			case !answered:
				a = principles.Result{Outcome: principles.Fail, Reason: "the review by " + rv.login + " didn't answer it"}
				if !plainLogin(rv.login) {
					a.Reason = "a review didn't answer it"
				}
			case a.Outcome == principles.Fail:
				a.Reason = reviewerWhy(rv.login, a.Reason)
			default:
				a.Reason = ""
			}
			if got == nil || (got.Outcome != principles.Fail && a.Outcome == principles.Fail) {
				a := a
				got = &a
			}
		}
		if got != nil {
			out[id] = *got
		}
	}
	return out, nil
}

// principleReview is one counting review's principle answers, by id: who
// gave it (a code host login, or "" when it can't be shown as one), and
// scope, the ids it could answer (an answer it doesn't give to one of
// those fails it).
type principleReview struct {
	login   string
	answers map[string]principles.Result
	scope   map[string]bool
}

// commentAnswerReviews is the verdict comments on ans's head that count and
// answer at least one principle in may (reviewerResults).
func (s *Server) commentAnswerReviews(ctx context.Context, ans mergeAnswer, may map[string]bool) ([]principleReview, error) {
	owner, name, _ := strings.Cut(ans.Repo, "/")
	comments, err := pullReads(s, ans.Repo).ChangeNotes(ctx, owner, name, ans.PR)
	if err != nil {
		return nil, err
	}
	who := ans.answerers
	var baseChanges []time.Time
	baseKnown, baseRead := false, false
	if who.base != nil && who.base.head == ans.Head {
		baseChanges, baseKnown, baseRead = who.base.changes, true, true
	}
	writers := map[string]bool{}
	lookups := 0
	var reviews []principleReview
	for _, c := range comments {
		login := strings.ToLower(c.Login)
		if login == "" || !c.Unedited || c.Standing == codehost.StandingOutsider ||
			strings.HasSuffix(login, "[bot]") || who.excluded[login] || (codehost.AccountNumber(c.AccountID) > 0 && who.ids[codehost.AccountNumber(c.AccountID)]) ||
			!isVerdictOn(c.Body, ans.Head) {
			continue
		}
		answers := commentAnswers(c.Body, may)
		if len(answers) == 0 {
			continue // answers none: leaves them waiting
		}
		if !baseRead {
			baseRead = true
			baseChanges, err = pullReads(s, ans.Repo).PullBaseChanges(ctx, owner, name, ans.PR)
			baseKnown = err == nil
			if err != nil && !errors.Is(err, github.ErrTimelineTooLong) {
				return nil, err
			}
		}
		if baseChangedAfter(baseChanges, baseKnown, c.At, 0, true) {
			continue // about another diff, or that can't be told
		}
		ok, seen := writers[login]
		if !seen {
			if lookups >= maxReviewerChecks {
				continue // past the cap: doesn't count
			}
			lookups++
			perm, id, err := pullReads(s, ans.Repo).Permission(ctx, owner, name, c.Login)
			if err != nil {
				return nil, err
			}
			ok = (perm == "admin" || perm == "maintain" || perm == "write") && !(id > 0 && who.ids[id])
			writers[login] = ok
		}
		if ok {
			reviews = append(reviews, principleReview{login: c.Login, answers: answers, scope: may})
		}
	}
	return reviews, nil
}

// errApprovalsUnchecked: approvals through Mergepace with principle answers
// may count, but something they need couldn't be read just now, so their
// answers can't be told (mergepaceApprovalsOn's unchecked). The principles
// then count as not read (fail closed).
var errApprovalsUnchecked = errors.New("approvals with principle answers couldn't be checked just now")

// approvalAnswers is the approvals through Mergepace on ans's head that
// count and answer at least one principle in asked (#3723), as the merge
// decision counts them (mergepaceApprovalsOn): bound to a working key or a
// connector account with write access, given on the base it merges into
// now, never from a session or key that claimed a task here, nor under
// review.other_person from whoever built it (reviewAnswerers.built), each
// reviewer once. Every one is looked at, not only as many as the merge
// needs, since each answer counts. Each may answer every id in asked. The
// approvals are read once first, so a head without answers costs no
// lookup.
func (s *Server) approvalAnswers(ctx context.Context, ans mergeAnswer, asked map[string]bool) ([]principleReview, error) {
	list, _, err := s.headApprovals(ctx, ans.Repo, ans.PR, ans.Head, ans.carryFrom())
	if err != nil {
		return nil, err
	}
	answered := func(a approvals.Approval) bool {
		for _, x := range a.Principles {
			if asked[x.ID] {
				return true
			}
		}
		return false
	}
	some := false
	for _, a := range list {
		some = some || answered(a)
	}
	if !some {
		return nil, nil
	}
	who := ans.answerers
	owner, name, _ := strings.Cut(ans.Repo, "/")
	writers := map[string]bool{}
	writer := func(login string) (bool, error) {
		l := strings.ToLower(login)
		if l == "" {
			return false, nil
		}
		if ok, seen := writers[l]; seen {
			return ok, nil
		}
		perm, id, err := pullReads(s, ans.Repo).Permission(ctx, owner, name, login)
		if err != nil {
			return false, err
		}
		ok := (perm == "admin" || perm == "maintain" || perm == "write") && !(id > 0 && who.ids[id])
		writers[l] = ok
		return ok, nil
	}
	// Approvals with answers always recorded their base: one saved
	// without (before #1631) has none, so it is left out unread.
	onBase := func(a approvals.Approval) bool { return a.OnBase(ans.base, "", nil) }
	var reviews []principleReview
	unchecked := s.mergepaceApprovalsCarried(ctx, ans.Repo, ans.PR, ans.Head, ans.carryFrom(), who.built, writer, onBase, func(a approvals.Approval) bool {
		if !answered(a) {
			// Answers none it is asked: leaves them waiting, as a
			// person's plain approval does.
			return false
		}
		login := ""
		if l, _, ok := strings.Cut(a.Agent, "/"); ok {
			login = strings.TrimSpace(l)
		}
		got := map[string]principles.Result{}
		for _, x := range a.Principles {
			if !asked[x.ID] {
				continue
			}
			res := principles.Result{Outcome: principles.Pass}
			if x.Result != approvals.AnswerPass {
				res = principles.Result{Outcome: principles.Fail, Reason: x.Reason} // anything else fails (fail closed)
			}
			if had, seen := got[x.ID]; !seen || had.Outcome != principles.Fail {
				got[x.ID] = res
			}
		}
		reviews = append(reviews, principleReview{login: login, answers: got, scope: asked})
		return false // every one counts
	})
	if unchecked {
		return nil, errApprovalsUnchecked
	}
	return reviews, nil
}

// principleOut is one principle in a can_merge answer.
type principleOut struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// From is the level that set it, as agents see it.
	From string `json:"from"`
	// CheckedBy: rule, reviewer or both. A reviewer answers those checked
	// by the reviewer or both.
	CheckedBy string `json:"checked_by"`
	// WhenFails: warn, block_merge or send_back.
	WhenFails string `json:"when_fails"`
	// Result: pass, fail, not_touched, waiting_for_review or waived (an
	// admin let this head merge although it fails: Let it merge, #3741).
	Result string `json:"result"`
	Why    string `json:"why,omitempty"`
	// Text is an organization's or a project's principle's text, sent
	// only to a caller with live code host write on a public repository
	// (callerWrites), whose principles a reader sees only as a count.
	Text string `json:"text,omitempty"`
	// ApprovePROnly: answered only through approve_pr, never in a
	// comment (a public repository's organization and project
	// principles, which a comment would show to everyone).
	ApprovePROnly bool `json:"approve_pr_only,omitempty"`
}

// principlesPart is the principles in a can_merge answer (#3470): one each
// that isn't Advise, and on a public repository the organization's and
// project's only as a count (PrinciplesCounted).
type principlesPart struct {
	Principles        []principleOut `json:"principles,omitempty"`
	PrinciplesCounted []string       `json:"principles_counted,omitempty"`
	// MustReadCheck is each must-read reference of the pull request's
	// task and whether a run of it received it (mustReadLines).
	MustReadCheck []mustReadCheckOut `json:"must_read_received,omitempty"`
}

// checkedByOut is how a principle is checked, as answers say it: a value
// that can't be read is both (both checks apply, fail closed).
func checkedByOut(r agentrules.Rule) string {
	switch {
	case r.RuleChecked() && r.ReviewerChecked():
		return agentrules.ByBoth
	case r.ReviewerChecked():
		return agentrules.ByReviewer
	default:
		return agentrules.ByRule
	}
}

// canMergePrinciples decides the principles on ans's head for a can_merge
// answer, as the merge rules check does, and applies them to ans: a
// failing Block-merge or Send-back principle, one still waiting for a
// review, or principles that couldn't be read just now (fail closed) keep
// it from merging, except under Watch only (they only report there). Warn
// only shows.
func (s *Server) canMergePrinciples(ctx context.Context, ans *mergeAnswer) principlesPart {
	if ans.Head == "" {
		return principlesPart{}
	}
	before := keptMustReadLines(s, ans.Repo, ans.PR, ans.Head)
	rep, err := s.checkPrinciples(ctx, *ans)
	if err != nil {
		s.Log.Debug("can merge: couldn't read the changes or reviews for the principles", "repo", ans.Repo, "pr", ans.PR, "err", err)
		rep = principleReport{Unread: true}
	} else if mustReadMoved(before, rep) {
		// A must-read read since the check was posted: the check says so
		// too, with no new commit (mustReadLines).
		s.queueCheck(ans.Repo, ans.PR)
	}
	noteRulesWait(ans, rep)
	part, rep, approveOnly := s.principlesFor(ctx, ans.Repo, rep)
	if !rep.holds() {
		return part
	}
	if m, known := s.modeOf(ans.Repo); known && m == settings.ModeWatch {
		return part // Watch only: they report what they would do
	}
	ans.Allowed, ans.MergeWith = false, ""
	ans.Why = strings.TrimSpace(ans.Why + " " + principlesWhy(rep, approveOnly))
	return part
}

// principlesFor is rep as the caller of a can_merge answer may see it,
// and the part that lists it. On a public repository an organization's
// and a project's principles show only as a count (PrinciplesCounted),
// except to a caller with live code host write on the repository
// (callerWrites, docs/design/projects "Rules text on public
// repositories"): a reviewer gets their ids and text, so it can answer
// them through approve_pr. The rep returned is Public only when they are
// counted for this caller; approveOnly is whether they are listed and may
// be answered only through approve_pr.
func (s *Server) principlesFor(ctx context.Context, repo string, rep principleReport) (part principlesPart, _ principleReport, approveOnly bool) {
	if rep.Public {
		for _, l := range rep.Lines {
			if countedOnly(l.Rule.From) {
				approveOnly = s.callerWrites(ctx, repo)
				rep.Public = !approveOnly
				break
			}
		}
	}
	var counted []principleResult
	for _, l := range rep.Lines {
		if l.MustRead != nil {
			part.MustReadCheck = append(part.MustReadCheck, mustReadOutOf(l))
			continue
		}
		if rep.Public && countedOnly(l.Rule.From) {
			counted = append(counted, l)
			continue
		}
		out := principleOut{ID: l.Rule.ID, Title: l.Rule.Title, From: l.Rule.From.Label,
			CheckedBy: checkedByOut(l.Rule), WhenFails: l.Rule.WhenFails, Result: string(l.Result.Outcome), Why: l.Result.Reason}
		if countedOnly(l.Rule.From) {
			out.Text = l.Rule.Text // its block may not be in the answer's rules
			out.ApprovePROnly = approveOnly
		}
		part.Principles = append(part.Principles, out)
	}
	if len(counted) > 0 {
		part.PrinciplesCounted = principleLines(principleReport{Public: true, Lines: counted})
	}
	return part, rep, approveOnly
}

// callerWrites is whether the caller of an answer about repo has live code
// host write on it: a connector account, or the person who made the access
// key it calls with, by their account ID, from the code host's answer (kept
// up to permTTL, as reads are). Not a grant, nor the shared API token
// (it names nobody), nor a key whose maker's account isn't known; an answer
// that can't be had is false (fail closed).
func (s *Server) callerWrites(ctx context.Context, repo string) bool {
	if s.App == nil || s.GitHub == nil {
		return false
	}
	login, id := "", int64(0)
	if u := mcpUser(ctx); u != nil {
		login, id = u.Login, u.ID
	} else if c, ok := ctx.Value(keyClaimsKey{}).(agenttoken.Claims); ok && c.Kind != agenttoken.KindWorker {
		login, id = c.By, c.ID
	}
	if strings.TrimSpace(login) == "" || id <= 0 {
		return false
	}
	perm, _, err := s.permissionWithID(ctx, login, id, repo, false, false)
	return err == nil && (perm == "admin" || perm == "maintain" || perm == "write")
}

// principlesWhy says why rep keeps a head from merging, and what to do.
// approveOnly: rep's organization and project principles are answered only
// through approve_pr (principlesFor).
func principlesWhy(rep principleReport, approveOnly bool) string {
	if rep.Unread {
		return "The principles couldn't be checked just now, so it doesn't merge yet: ask again in a minute."
	}
	name := func(ls []principleResult) string {
		if len(ls) == 1 && !(rep.Public && countedOnly(ls[0].Rule.From)) {
			return "the principle " + ls[0].Rule.Title
		}
		return plural(len(ls), "principle", "principles")
	}
	if b := rep.blocking(); len(b) > 0 {
		var prin, read []principleResult
		for _, l := range b {
			if l.MustRead != nil {
				read = append(read, l)
			} else {
				prin = append(prin, l)
			}
		}
		why := mustReadWhy(read)
		if len(prin) > 0 {
			why = strings.TrimSpace("It doesn't merge while " + name(prin) + oneOr(len(prin) == 1, " fails", " fail") + ": a newer commit that passes " + oneOr(len(prin) == 1, "it", "them") + " can merge. " + why)
		}
		return why
	}
	w := rep.waiting()
	for _, l := range w {
		if approveOnly && countedOnly(l.Rule.From) {
			return "It doesn't merge until a review answers " + name(w) + ": the reviewer answers " + oneOr(len(w) == 1, "it", "them") + " with approve_pr's principles. This repository is public, so a workspace's principles are never answered in a comment."
		}
	}
	return "It doesn't merge until a review answers " + name(w) + ": the reviewer answers it with approve_pr's principles, or adds a line \"Principle <id>: Pass\" or \"Principle <id>: Fail: <reason>\" next to its verdict line."
}

// Must-read on the merge check and can_merge (docs/design/mustread, "What
// counts as received"; build order 4, #1228). For a pull request whose task
// an agent claimed through Mergepace, each must-read reference its builder
// gets (mustread.Select, at the version the task keeps) is one line: "✓
// Read: Database guide 4f2a91c" once a run of the task received it, else
// "Not received", which does what the level's choice
// (must_read.not_received) does for a principle, through the same lines:
// Warn shows it, Send it back holds the head and sends a builder back
// (noteSendBack), Block the merge holds it until a newer commit or an
// admin's Let it merge. A receipt counts for a task when its run held the
// task's claim, or claimed it last (receiptTasks), so reading it and
// asking can_merge again is enough: no new commit is needed.
//
// It holds nothing for a pull request no agent claimed, for one whose task
// keeps no version of the reference (it was marked after the work started:
// the line says so), and for a reference whose text can't be read (admins
// get a Needs-you item instead: mustReadUnreadNeed). A line is a receipt of
// the text, never proof that it was followed.

// MustReadReceiptStore reads and saves what runs received (store.DB's
// ReferenceReceipts and SaveReferenceReceipt), found on the launcher store
// as ReferenceReceiptStore is. Without it, no must-read line is shown.
type MustReadReceiptStore interface {
	ReferenceReceiptStore
	ReferenceReceipts(ctx context.Context, repo, run string) ([]store.ReferenceReceipt, error)
}

// mustReadIDPrefix starts a must-read line's id ("mustread:7"), which a
// waiver saves as a principle's id.
const mustReadIDPrefix = "mustread:"

// mustReadLine is what a must-read line on the check says beyond its
// result.
type mustReadLine struct {
	// Version is the version the task keeps.
	Version string
	// Part: its text is longer than one answer serves
	// (sources.MaxDocBytes), so the agent got its first part only. That
	// counts as received (nothing more can be), and the line says so.
	Part bool
	// After: the task keeps no version of it, so it was marked after the
	// work started: it holds nothing.
	After bool
}

// mustReadChoice is the level's "When a must-read wasn't received" in
// force for repo: not set is Send it back, and a value that can't be read
// counts as Block the merge (fail closed).
func mustReadChoice(ctx context.Context, s *Server, repo string) string {
	if s.levelsOn(ctx) {
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil || lv == nil {
			return agentrules.BlockMerge
		}
		r := lv.eff.Get(levels.MustReadNotReceived)
		if !r.Set {
			return config.MustReadNotReceivedDefault
		}
		v, _ := r.Value.(string)
		return config.CleanMustReadNotReceived(v)
	}
	if s.Settings == nil {
		return config.MustReadNotReceivedDefault
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return agentrules.BlockMerge
	}
	return cfg.MustReadNotReceivedIn()
}

// mustReadLines are the must-read lines of ans's head, and the must-read
// references in force that can't be read (for Needs you). An error is a
// saved fact that couldn't be read: nothing is decided from it (the check
// tries again, can_merge doesn't allow the merge).
func mustReadLines(ctx context.Context, s *Server, ans mergeAnswer) ([]principleResult, []unreadRef, error) {
	kept, okKept := s.Launch.Store.(MustReadStore)
	got, okGot := s.Launch.Store.(MustReadReceiptStore)
	if !okKept || !okGot || len(ans.tasks) == 0 {
		return nil, nil, nil
	}
	refs, unread := refsInForce(ctx, s, ans.Repo)
	task := ""
	for _, t := range ans.tasks {
		used, err := kept.UsedReferenceVersions(ctx, ans.Repo, mustReadUsedBy(t))
		if err != nil {
			return nil, nil, err
		}
		if len(used) > 0 {
			task = t
			break
		}
	}
	if task == "" {
		// No version kept: a person's pull request, or work that started
		// before anything was marked. Only claimed work says so, and the
		// first task an agent claimed stands for it: its claim's files and
		// its receipts are the ones that count.
		for _, t := range ans.tasks {
			claimed, err := s.taskClaimed(ctx, ans.Repo, []string{t})
			if err != nil {
				return nil, unread, nil
			}
			if claimed {
				task = t
				break
			}
		}
		if task == "" {
			return nil, unread, nil
		}
	}
	m := mustReader{served: func(context.Context, string) ([]servedRef, error) { return refs, nil }, db: kept, log: s.Log, now: s.Now}
	usedBy := mustReadUsedBy(task)
	cands, ok := m.cands(ctx, ans.Repo, usedBy, refs)
	if !ok {
		return nil, nil, fmt.Errorf("the must-read versions of %s couldn't be read", task)
	}
	var have []mustread.Read
	rs, err := got.ReferenceReceipts(ctx, ans.Repo, usedBy)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rs {
		have = append(have, mustread.Read{ID: strconv.FormatInt(r.ReferenceID, 10), Version: r.Version})
	}
	claimed := claimPathsOf(ctx, s.Events, s.TaskClaims, ans.Repo, []string{task})
	return mustReadDecideIn(cands, refs, ans.files, claimed, have, mustReadChoice(ctx, s, ans.Repo)), unread, nil
}

// claimPathsOf are the files the claims of tasks covered (the claim's own
// paths and those added with add_files), from the recent events and the
// saved claims. Empty when they can't be read or none was kept: then
// nothing is known about what the claim covered (mustReadDecideIn).
func claimPathsOf(ctx context.Context, log *events.Log, saved func(context.Context, string, []string) ([]events.Event, error), repo string, tasks []string) []string {
	is := map[string]bool{}
	for _, t := range tasks {
		is[strings.ToLower(strings.TrimSpace(t))] = true
	}
	var out []string
	add := func(es []events.Event) {
		for _, e := range es {
			if (e.Kind == events.ClaimGranted || e.Kind == events.ClaimPathsAdded) && is[strings.ToLower(strings.TrimSpace(e.Task))] {
				out = append(out, e.Paths.List()...)
			}
		}
	}
	if log != nil {
		add(log.Recent(repo, maxMergeClaimEvents))
	}
	if saved != nil {
		if es, err := saved(ctx, repo, tasks); err == nil {
			add(es)
		}
	}
	return out
}

// mustReadDecide is the lines for cands (the must-read references in
// force, at the versions the task keeps) for a builder whose pull request
// changes files, with the receipts have and the level's choice: one line
// each, higher levels first, as mustread.Select lists them.
func mustReadDecide(cands []mustReadCand, refs []servedRef, files []string, have []mustread.Read, choice string) []principleResult {
	return mustReadDecideIn(cands, refs, files, nil, have, choice)
}

// mustReadDecideIn is mustReadDecide knowing the files the task's claim
// covered (claimed; empty when unknown). A must-read the task keeps no
// version of, that the claim's files never matched, wasn't marked after
// the work started: only the pull request's other files bring it in. It
// waits to be read, at the version pinned now (#1662). One the claim's
// files do match, and one with no claim files known, still says it was
// marked after.
func mustReadDecideIn(cands []mustReadCand, refs []servedRef, files, claimed []string, have []mustread.Read, choice string) []principleResult {
	in := make([]mustread.Ref, len(cands))
	byID := map[string]mustReadCand{}
	for i, c := range cands {
		in[i] = c.ref
		byID[c.ref.ID] = c
	}
	from := map[int64]servedRef{}
	for _, r := range refs {
		from[r.out.ID] = r
	}
	kept := map[string]bool{}
	for _, c := range cands {
		kept[c.ref.ID] = c.kept
		// The claim's paths are globs matched as file names: a must-read for one
		// file marked after a claim on web/** counts as brought in from outside
		// (the stricter side, as claims pick must-reads).
		if !c.kept && len(claimed) > 0 && len(mustread.Select([]mustread.Ref{c.ref}, agentrules.RoleBuilder, claimed).List) == 0 {
			kept[c.ref.ID] = true
		}
	}
	lines := mustread.Lines(mustread.Select(in, agentrules.RoleBuilder, files).List, kept, have)
	out := make([]principleResult, 0, len(lines))
	for _, l := range lines {
		r, c := l.Ref, byID[l.Ref.ID]
		sr := from[c.id]
		line := &mustReadLine{Version: r.Version, After: l.After, Part: cutWhenRead(sr.ref, c.text)}
		rule := agentrules.Rule{Title: c.title, From: sr.out.From}
		rule.ID, rule.WhenFails = mustReadIDPrefix+r.ID, choice
		res := principles.Result{Outcome: principles.Pass}
		if !l.Received && !l.After {
			res = principles.Result{Outcome: principles.Fail, Reason: fmt.Sprintf("Not received: %s (version %s)", c.title, short(r.Version))}
		}
		out = append(out, principleResult{Rule: rule, Result: res, MustRead: line})
	}
	return out
}

// cutWhenRead is whether the part of ref's text that counts as received (a
// document, a folder's first document, a skill's SKILL.md: receivedWhole)
// is cut to sources.MaxDocBytes when it is served.
func cutWhenRead(ref agentrules.Reference, text string) bool {
	if ref.IsSkill() {
		files, err := sources.DecodeSkill(text)
		if err != nil {
			return false
		}
		for _, f := range files {
			if f.Path == agentrules.SkillFile {
				return sources.CutText(f.Text) != f.Text
			}
		}
		return false
	}
	if _, bodies, folder := sources.FolderDocs(ref.Source, ref.Address, text); folder {
		return len(bodies) > 0 && sources.CutText(bodies[0]) != bodies[0]
	}
	return sources.CutText(text) != text
}

// mustReadLineText is a must-read line on the check: "✓ Read: Database
// guide 4f2a91c", or what is missing and what to do next. It never says
// the text was followed.
func mustReadLineText(l principleResult) string {
	m, title := l.MustRead, l.Rule.Title
	v := short(m.Version)
	switch {
	case m.After:
		return "· " + title + " " + v + ": marked after this started, so nothing waits for it"
	case l.Result.Outcome == waivedOutcome:
		return "⚠ Not received: " + title + " (version " + v + "): let merge on this commit by " + cmpName(l.WaivedBy, "an admin") + " (a newer commit is checked again)"
	case l.Result.Outcome == principles.Fail:
		mark := "⚠"
		if blocks(l.Rule) {
			mark = "✗"
		}
		return mark + " Not received: " + title + " (version " + v + "). **Next:** the agent reads it and checks its change."
	case m.Part:
		return fmt.Sprintf("✓ Read: %s %s (only its first %d KB: the rest is cut, so it wasn't read whole)", title, v, sources.MaxDocBytes/1024)
	}
	return "✓ Read: " + title + " " + v
}

// mustReadText is the check's must-read part, under its own heading; ""
// when there's none.
func mustReadText(rep principleReport) string {
	var lines []string
	for _, l := range rep.Lines {
		if l.MustRead != nil {
			lines = append(lines, mustReadLineText(l))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "**Must read** (an agent of this task got the text; that doesn't show it was followed):\n- " + strings.Join(lines, "\n- ")
}

// keptMustRead is a head's must-read lines as its latest check decided
// them, for what reads the saved results with no read of its own
// (savedReport: a send back after a restart of the dispatcher's memory,
// Let it merge).
type keptMustRead struct {
	head  string
	lines []principleResult
}

// keepMustRead keeps rep's must-read lines for head, pull request pr's in
// repo, and unread, the must-read references of repo that can't be read.
// Both are worked out again by every check from saved facts (the kept
// versions, the receipts and the references): nothing new is read.
func keepMustRead(s *Server, repo string, pr int, head string, rep principleReport, unread []unreadRef) {
	var lines []principleResult
	for _, l := range rep.Lines {
		if l.MustRead != nil {
			lines = append(lines, l)
		}
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	key := checkKey(repo, pr)
	if len(lines) == 0 || head == "" {
		delete(q.mustRead, key)
	} else {
		if _, ok := q.mustRead[key]; q.mustRead == nil || (!ok && len(q.mustRead) >= 10*checkQueued) {
			q.mustRead = map[string]keptMustRead{} // bounded like answers
		}
		q.mustRead[key] = keptMustRead{head: strings.ToLower(head), lines: lines}
	}
	repo = strings.ToLower(repo)
	if len(unread) == 0 {
		delete(q.mustReadUnread, repo)
		return
	}
	if _, ok := q.mustReadUnread[repo]; q.mustReadUnread == nil || (!ok && len(q.mustReadUnread) >= 10*checkQueued) {
		q.mustReadUnread = map[string][]unreadRef{}
	}
	q.mustReadUnread[repo] = unread
}

// keptMustReadLines are the must-read lines kept for head of pull request
// pr in repo (keepMustRead), with the waivers on head applied by the
// caller; none for another head.
func keptMustReadLines(s *Server, repo string, pr int, head string) []principleResult {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	k, ok := q.mustRead[checkKey(repo, pr)]
	if !ok || k.head != strings.ToLower(head) {
		return nil
	}
	out := make([]principleResult, len(k.lines))
	copy(out, k.lines)
	return out
}

// keptMustReadRule is the rule of must-read line id on head of pull
// request pr in repo, as its latest check kept it, for Let it merge: false
// when none is kept or it doesn't block.
func keptMustReadRule(s *Server, repo string, pr int, head, id string) (agentrules.Rule, bool) {
	for _, l := range keptMustReadLines(s, repo, pr, head) {
		if l.Rule.ID == id && blocks(l.Rule) && l.Result.Outcome == principles.Fail {
			return l.Rule, true
		}
	}
	return agentrules.Rule{}, false
}

// mustReadUnread is repo's must-read references that can't be read, as
// its latest check found them (keepMustRead): read from memory, so a page
// never waits on another service.
func mustReadUnread(s *Server, repo string) []unreadRef {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]unreadRef(nil), q.mustReadUnread[strings.ToLower(repo)]...)
}

// mustReadCheckOut is one must-read reference in a can_merge answer.
type mustReadCheckOut struct {
	// ID names it to get_reference, with Version.
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Version string `json:"version"`
	// Received: a run of the task got its text (not that it followed it).
	Received bool `json:"received"`
	// WhenMissing: warn, send_back or block_merge.
	WhenMissing string `json:"when_missing"`
	// Note says what else is true: only its first part was served, it was
	// marked after the work started, or an admin let this commit merge.
	Note string `json:"note,omitempty"`
}

// mustReadOutOf is must-read line l as can_merge lists it.
func mustReadOutOf(l principleResult) mustReadCheckOut {
	id, _ := strconv.ParseInt(strings.TrimPrefix(l.Rule.ID, mustReadIDPrefix), 10, 64)
	out := mustReadCheckOut{ID: id, Title: l.Rule.Title, Version: l.MustRead.Version, WhenMissing: l.Rule.WhenFails,
		Received: l.Result.Outcome == principles.Pass && !l.MustRead.After}
	switch {
	case l.MustRead.After:
		out.Note = "Marked after this work started, so nothing waits for it."
	case l.Result.Outcome == waivedOutcome:
		out.Note = "Not received, but an admin let this commit merge."
	case l.Result.Outcome == principles.Fail:
		out.Note = "Not received. Read it with get_reference, its id and its version, then ask can_merge again: no new commit is needed."
	case l.MustRead.Part:
		out.Note = fmt.Sprintf("Only its first %d KB is served; the rest is cut.", sources.MaxDocBytes/1024)
	}
	return out
}

// mustReadWhy says why the must-read lines read keep a head from
// merging, and what to do; "" for none.
func mustReadWhy(read []principleResult) string {
	switch len(read) {
	case 0:
		return ""
	case 1:
		return "It doesn't merge until the agent reads " + read[0].Rule.Title + " (version " + short(read[0].MustRead.Version) + ") with get_reference and asks can_merge again: no new commit is needed."
	}
	return fmt.Sprintf("It doesn't merge until the agent reads the %d texts must_read_received lists as not received, with get_reference, and asks can_merge again: no new commit is needed.", len(read))
}

// mustReadWords puts the check's words for a head held only by must-read
// lines (blocking): what wasn't received and what the agent does next,
// which needs no new commit. A head a principle holds too keeps the
// principle's words.
func mustReadWords(m *message.Message, blocking []principleResult) {
	if len(blocking) == 0 {
		return
	}
	for _, l := range blocking {
		if l.MustRead == nil {
			return
		}
	}
	m.State = message.Blocked
	if len(blocking) == 1 {
		t := blocking[0].Rule.Title
		m.What = checkmsg.FitTitle(message.Blocked, "“%s” wasn't read", t)
		m.Why = "The agent that built it didn't receive “" + t + "”, which its agents must read."
	} else {
		m.What = fmt.Sprintf("%d must-read texts weren't read", len(blocking))
		m.Why = fmt.Sprintf("The agent that built it didn't receive %d texts its agents must read.", len(blocking))
	}
	m.Next = "The agent reads them with get_reference and asks can_merge again. No new commit is needed."
}

// mustReadMoved is whether rep's must-read lines say other than before,
// the lines kept for the same head: one received since, or newly missing.
func mustReadMoved(before []principleResult, rep principleReport) bool {
	was := map[string]principles.Outcome{}
	for _, l := range before {
		was[l.Rule.ID] = l.Result.Outcome
	}
	n := 0
	for _, l := range rep.Lines {
		if l.MustRead == nil {
			continue
		}
		n++
		if o, ok := was[l.Rule.ID]; !ok || o != l.Result.Outcome {
			return true
		}
	}
	return n != len(before)
}
