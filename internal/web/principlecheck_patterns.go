package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// The code and test patterns in force (#3677; docs/design/projects, "Rule
// checks (no AI)"): code_without_tests uses the patterns saved for the
// repository, not those found on the default branch just now. The first
// find from a whole tree is kept as found (nothing was in force before);
// after that a newly found code pattern is in force at once (stricter)
// and a newly found test pattern waits for an admin (looser):
// principles.Patterns.Merge. They are saved per repository in the
// database, so a restart or another server copy neither finds a pattern
// "new" again nor puts one in force on its own.

// PrinciplePatternStore keeps each repository's code and test patterns in
// force (store.DB).
type PrinciplePatternStore interface {
	PrinciplePatterns(ctx context.Context, repo string) (principles.Patterns, bool, error)
	UpdatePrinciplePatterns(ctx context.Context, repo string, fn func(saved principles.Patterns, ok bool) (principles.Patterns, bool)) (principles.Patterns, error)
}

// KeepPrinciplePatterns makes code_without_tests keep the code and test
// patterns in force in db. Without it (no database) they are kept in
// memory only, so a restart finds them again as a first find.
func (s *Server) KeepPrinciplePatterns(db PrinciplePatternStore) {
	q := s.queue()
	q.mu.Lock()
	q.patternDB = db
	q.mu.Unlock()
}

// patternsMost bounds the repositories whose patterns are kept in memory.
const patternsMost = 5000

// patternsInForce merges the patterns found in files, the default branch's
// (read false: they couldn't be read; whole false: the tree was cut
// short), into repo's saved ones and answers those in force. known is
// false when they aren't known: nothing saved or kept here and nothing
// read (fail closed). sure is false when a decision from them shouldn't be
// kept, as something was missing just now that may be there next time. A
// first find from a tree cut short is used for this decision but not
// saved, so a later whole read keeps every test pattern it finds.
func (s *Server) patternsInForce(ctx context.Context, repo string, files []string, read, whole bool) (p principles.Patterns, known, sure bool) {
	var found []principles.Pair
	if read {
		found = principles.FindPatterns(files)
	}
	first := func() principles.Patterns {
		p, _ := principles.Patterns{}.Merge(found, false)
		return p
	}
	q := s.queue()
	q.mu.Lock()
	db := q.patternDB
	q.mu.Unlock()
	if db == nil {
		q.mu.Lock()
		defer q.mu.Unlock()
		saved, have := q.patterns[strings.ToLower(repo)]
		switch {
		case !read:
			return saved, have, false
		case !have && !whole:
			return first(), true, false
		}
		next, _ := saved.Merge(found, have)
		q.keepPatternsLocked(repo, next)
		return next, true, whole
	}
	var had bool
	got, err := db.UpdatePrinciplePatterns(ctx, repo, func(saved principles.Patterns, have bool) (principles.Patterns, bool) {
		had = have
		if !read || (!have && !whole) {
			return saved, false
		}
		return saved.Merge(found, have)
	})
	if err != nil {
		// The patterns last in force here; a newly found code pattern
		// still applies (stricter), nothing gets looser.
		s.Log.Debug("merge check: couldn't read the code and test patterns in force; using the last ones read here", "repo", repo, "err", err)
		q.mu.Lock()
		saved, have := q.patterns[strings.ToLower(repo)]
		q.mu.Unlock()
		if !have {
			return principles.Patterns{}, false, false
		}
		if read {
			saved, _ = saved.Merge(found, true)
		}
		return saved, true, false
	}
	switch {
	case !had && !read:
		return principles.Patterns{}, false, false
	case !had && !whole:
		return first(), true, false
	}
	q.mu.Lock()
	q.keepPatternsLocked(repo, got)
	q.mu.Unlock()
	return got, true, read && whole
}

// savedPatterns is repo's patterns in force as saved (or kept here,
// without a database), for the results' version; a repository with none
// saved yet has none. ok is false when they couldn't be read: the saved
// results aren't used then.
func (s *Server) savedPatterns(ctx context.Context, repo string) (principles.Patterns, bool) {
	q := s.queue()
	q.mu.Lock()
	db := q.patternDB
	kept := q.patterns[strings.ToLower(repo)]
	q.mu.Unlock()
	if db == nil {
		return kept, true
	}
	p, _, err := db.PrinciplePatterns(ctx, repo)
	if err != nil {
		return principles.Patterns{}, false
	}
	return p, true
}

// testsKnown is what a rule's panel says of repo's tests: the test patterns
// in force, or, before a change was checked, those its kept file list
// shows. It reads nothing from the code host.
func testsKnown(ctx context.Context, s *Server, repo string) knowledge.TestsKnown {
	q := s.queue()
	q.mu.Lock()
	db := q.patternDB
	p, have := q.patterns[strings.ToLower(repo)]
	q.mu.Unlock()
	if db != nil {
		saved, ok, err := db.PrinciplePatterns(ctx, repo)
		if err != nil {
			return knowledge.TestsKnown{}
		}
		p, have = saved, ok
	}
	if !have {
		t, ok := s.trees().Cached(repo)
		if !ok {
			return knowledge.TestsKnown{}
		}
		p, _ = principles.Patterns{}.Merge(principles.FindPatterns(t.Files), false)
	}
	return knowledge.TestsKnown{Read: true, Patterns: slices.Clone(p.Tests)}
}

// keepPatternsLocked keeps p as repo's patterns last read here. q.mu is
// held.
func (q *checkQueue) keepPatternsLocked(repo string, p principles.Patterns) {
	if q.patterns == nil {
		q.patterns = map[string]principles.Patterns{}
	}
	key := strings.ToLower(repo)
	if _, have := q.patterns[key]; !have && len(q.patterns) >= patternsMost {
		for k := range q.patterns { // full: drop one, read again when needed
			delete(q.patterns, k)
			break
		}
	}
	q.patterns[key] = p
}

// withPatterns is version, the principles' key, with the code and test
// patterns in force: the waiting ones and the answers change no result.
func withPatterns(version string, p principles.Patterns) string {
	b, _ := json.Marshal(struct {
		Code  []string `json:"code"`
		Tests []string `json:"tests"`
	}{p.Code, p.Tests})
	sum := sha256.Sum256(b)
	return version + "-" + hex.EncodeToString(sum[:6])
}

// New test files in Needs you (#3677; docs/design/projects, "Rule checks
// (no AI)"): a test pattern found after the first find waits as a
// "Looser:" item until an admin accepts it (it counts as tests from then
// on) or ignores it (it isn't asked about again). Accepting records who
// and when in the saved patterns, adds a SettingChanged event, and checks
// the open pull requests again, as other rule changes do; ignoring changes
// no decision, so nothing is checked again.

// testFilesAcceptPath and testFilesIgnorePath are, under a repository's
// path, where the item's Accept and Ignore post.
const (
	testFilesAcceptPath = "/test-files/accept"
	testFilesIgnorePath = "/test-files/ignore"
)

// testFilesFormMax bounds the form an Accept or Ignore posts.
const testFilesFormMax = 4 << 10

const (
	testFilesName        = "Files counted as tests"
	testFilesRefused     = "Only an admin of this repository can accept or ignore new test files. Ask one of them."
	testFilesGone        = "Those test files aren't waiting any more. The list below is as it is now."
	testFilesSaveProblem = "Couldn't save that just now, so nothing changed. Try again in a minute."
)

// testFilesNeed is the Needs you item: the test patterns waiting for an
// admin, oldest first (at most principles.MostWaiting). Admin: the viewer
// may press Accept and Ignore.
type testFilesNeed struct {
	Patterns []string
	Admin    bool
}

// testFilesNeedFor is repo's item for the viewer on r; nil when no test
// pattern waits, or the patterns can't be read just now (nothing waiting
// is used meanwhile either).
func (s *Server) testFilesNeedFor(ctx context.Context, r *http.Request, repo string) *testFilesNeed {
	p, ok := s.savedPatterns(ctx, repo)
	if !ok || len(p.Waiting) == 0 {
		return nil
	}
	n := &testFilesNeed{Patterns: slices.Clone(p.Waiting)}
	if !agentCall(r) {
		if ok, err := s.editAccess(ctx, r, repo, false); err == nil && ok {
			n.Admin = true
		}
	}
	return n
}

// decideTestFiles is POST /r/{owner}/{name}/test-files/accept and
// /test-files/ignore: an admin's answer to a waiting test pattern (the
// form's test). The admin check is made again here, whatever the page
// showed; an agent's call is refused.
func (s *Server) decideTestFiles(w http.ResponseWriter, r *http.Request) {
	accept := strings.HasSuffix(r.URL.Path, testFilesAcceptPath)
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, testFilesFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if agentCall(r) {
		s.liveFail(w, r, repo, msgAgentsCantChangeSettings, http.StatusForbidden)
		return
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.liveFail(w, r, repo, testFilesRefused, http.StatusForbidden)
		return
	}
	test := r.PostFormValue("test")
	login, _ := s.userID(r)
	by := pagePauseBy(login)
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	before, after, decided, err := s.decidePattern(ctx, repo, test, accept, by)
	switch {
	case err != nil:
		s.Log.Warn("new test files: saving an answer", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, testFilesSaveProblem, http.StatusServiceUnavailable)
		return
	case !decided:
		s.liveFail(w, r, repo, testFilesGone, http.StatusConflict)
		return
	}
	if accept {
		s.Log.Info("new test files accepted", "repo", repo, "pattern", test, "by", by)
		s.addSettingChanged(repo, by, []settingMove{{name: testFilesName,
			was: strings.Join(before.Tests, ", "), now: strings.Join(after.Tests, ", "), looser: true}}, true)
		// More files count as tests now: the open pull requests are
		// decided again (their saved results were under the patterns
		// before, withPatterns).
		s.forgetMerge(repo)
		s.queueRepoChecks(repo)
	} else {
		s.Log.Info("new test files ignored", "repo", repo, "pattern", test, "by", by)
	}
	if s.liveApply(w, r, repo, decidedTestFilesCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// decidedTestFilesCards is the change answering a waiting test pattern
// makes to the kept cards: none. The Needs you item is built again for each
// viewer from the saved patterns, so the answer already shows it gone. Which
// pull requests the patterns now change can't be said without deciding them
// again, so the cards only age and the read behind the answer shows it.
func decidedTestFilesCards(*liveData) {}

// decidePattern accepts (or ignores) the waiting test pattern test of
// repo's saved patterns as by, now, and keeps the result here. before and
// after are the patterns around the answer; decided is false when test
// isn't waiting (answered meanwhile, by another admin or another server
// copy, or never found). Nothing saved is nothing decided.
func (s *Server) decidePattern(ctx context.Context, repo, test string, accept bool, by string) (before, after principles.Patterns, decided bool, err error) {
	at := s.now()
	decide := func(p principles.Patterns) (principles.Patterns, bool) {
		if accept {
			return p.Accept(test, by, at)
		}
		return p.Ignore(test, by, at)
	}
	q := s.queue()
	q.mu.Lock()
	db := q.patternDB
	if db == nil {
		defer q.mu.Unlock()
		saved, have := q.patterns[strings.ToLower(repo)]
		if !have {
			return saved, saved, false, nil
		}
		next, ok := decide(saved)
		if ok {
			q.keepPatternsLocked(repo, next)
		}
		return saved, next, ok, nil
	}
	q.mu.Unlock()
	after, err = db.UpdatePrinciplePatterns(ctx, repo, func(saved principles.Patterns, have bool) (principles.Patterns, bool) {
		before, decided = saved, false
		if !have {
			return saved, false
		}
		next, ok := decide(saved)
		decided = ok
		return next, ok
	})
	if err != nil {
		return principles.Patterns{}, principles.Patterns{}, false, err
	}
	if decided {
		q.mu.Lock()
		q.keepPatternsLocked(repo, after)
		q.mu.Unlock()
	}
	return before, after, decided, nil
}
