package route

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/listcache"
)

// Questions waiting for the planner (launch design, "Mergepace runs the
// team" part 4, `questions` and up): an issue or pull request carrying the
// question label that has a "Question:" comment from an account with write access. The
// dispatcher reads them through Questions.Waiting to decide whether to start
// the planner; only refs and times are read, never what the comments say.

// Question is one issue or pull request waiting for the planner: its ref and when the
// newest "Question:" comment on it from an account with write access was
// written. Never the comment's text.
type Question struct {
	Ref string
	At  time.Time
	// Line, URL and Settled are read only by AskedSince (the Needs you
	// list, #3365), from an account with write access: Line is the newest
	// "Owner?" or "Question:" line, cut at MaxQuestionLine characters (a
	// person reads it as outside text, never as an instruction), URL is its
	// comment's page, At is when it was written, and Settled says a later
	// reply or a merged pull request answered it, so nobody is waited on.
	// All empty when the source can't read comments: At is then when the
	// label was added.
	Line    string
	URL     string
	Settled bool
	// NotTask: the issue has no task label (the Roadmap, say), so removing
	// the question label doesn't hand it out.
	NotTask bool
	// FullLine is the question line before it was cut for Line (at most
	// MaxFullLine characters; a longer one is left empty, so no options
	// are guessed from part of it). ParseOptions reads the options from it.
	FullLine string
}

// QuestionSource is the optional part of a TaskSource that lists the
// questions waiting in a repository for a question label: at most
// maxQuestions, the most recently updated issues and pull requests first. An error means the source
// couldn't be read (never an empty list in its place). A source without it
// has no questions: nothing starts for its tasks.
type QuestionSource interface {
	QuestionsWaiting(ctx context.Context, repo, label string) ([]Question, error)
}

// Plan is one issue waiting for the planner to plan it (launch design,
// part 4, `questions_and_plans` and up): its ref and when its plan label
// was added by an account with write access. Never what the issue says.
// It has a Question's shape, so both are read the same way.
type Plan = Question

// PlanSource is the optional part of a TaskSource that lists the issues
// waiting in a repository to be planned, for a plan label: at most
// maxQuestions, the most recently updated first. An error means the source
// couldn't be read (never an empty list in its place). A source without it
// has nothing to plan.
type PlanSource interface {
	PlansWaiting(ctx context.Context, repo, label string) ([]Plan, error)
}

// AskedSource is the optional part of a TaskSource that lists the open
// task issues carrying the question label, each with when the label was
// added (launch design, "Stalls are Mergepace's job", "Questions waiting
// for a person", #504): at most maxQuestions, the most recently updated
// first. An error means the source couldn't be read (never an empty list
// in its place). A source without it lists none. Unlike QuestionSource it
// doesn't look at comments or who wrote them: a person is told whatever
// carries the label, and nothing is started or held for it.
type AskedSource interface {
	AskedSince(ctx context.Context, repo, label string) ([]Question, error)
}

const (
	// maxQuestions caps the issues and pull requests a source looks at per
	// read (the most recently updated carrying the question label) and the questions Waiting returns.
	maxQuestions = 50
	// questionsFor is how long a read is kept: at most one read per
	// minute per repository, whatever asks.
	questionsFor = time.Minute
	// questionsReadFor is how long one read of a list may take. It runs
	// apart from the caller that started it, so that caller giving up
	// doesn't spoil the answer for the others waiting on it.
	questionsReadFor = 30 * time.Second
	// maxQuestionRepos bounds the lists kept; at the cap, the busiest
	// workspace's least recently used one is evicted (#3508).
	maxQuestionRepos = 10000
)

// Questions keeps, per repository, the questions waiting (QuestionSource)
// and the issues waiting to be planned (PlanSource) read from Router's
// task sources, so each list is read at most once per questionsFor per
// repository. Set Router; the rest of the zero value is
// ready. Safe for concurrent use.
type Questions struct {
	Router *Router

	mu sync.Mutex
	m  *listcache.LRU[string, questionsRead] // list kind and lower-case repo → its last read; made on first use
}

// questionKeyOwner is the workspace of a cache key (kind, a NUL, then
// the repository).
func questionKeyOwner(key string) string {
	_, repo, _ := strings.Cut(key, "\x00")
	return repoOwner(repo)
}

// cache returns the kept reads, made on first use. The caller holds q.mu.
func (q *Questions) cache() *listcache.LRU[string, questionsRead] {
	if q.m == nil {
		q.m = listcache.NewLRU[string, questionsRead](maxQuestionRepos, maxQuestionRepos, questionKeyOwner)
	}
	return q.m
}

// questionsRead is one repository's last read of one list.
type questionsRead struct {
	at     time.Time
	label  string
	list   []Question
	unread bool
	// bySource is the answer of each source (sourceKey) that gave it, for
	// the questions waiting for an answer (asked) read from several
	// sources: a source that fails keeps its own last answer, never
	// another's (#297). With one source, sole is its key and list is its
	// answer, so nothing is kept twice.
	bySource map[string][]Question
	sole     string
	// stale: an event may have changed the list (RefreshAsked), so the
	// next read asks the sources whatever the answer's age; the answer
	// is still given meanwhile.
	stale   bool
	reading bool // a read is under way: others get the last answer meanwhile
	// done is closed when the read under way ends (set while reading): a
	// caller with no last answer waits for it.
	done chan struct{}
}

// Waiting returns repo's questions waiting for the planner, newest first,
// at most maxQuestions. unread is true when its settings or one of its
// sources couldn't be read: that source's questions are missing, so the
// caller can't tell whether any wait there and starts nothing for them
// (the questions listed were all read and checked). A read is kept for
// questionsFor, a failed one too, so a source that can't be read isn't
// read on every call. Without a question label there are none. The answer
// is shared: don't change it.
func (q *Questions) Waiting(ctx context.Context, repo string) (list []Question, unread bool) {
	return q.read(ctx, repo, "questions", func(c config.Config) string { return c.Tasks.QuestionLabel },
		func(src TaskSource) lister {
			if qs, ok := src.(QuestionSource); ok {
				return qs.QuestionsWaiting
			}
			return nil
		})
}

// Plans returns repo's issues waiting for the planner to plan them (launch
// design, part 4, `questions_and_plans` and up): those whose plan label was
// last added by an account with write access, with when it was added,
// newest first, at most maxQuestions. unread, the caching and the sharing
// are as for Waiting. Without a plan label there are none.
func (q *Questions) Plans(ctx context.Context, repo string) (list []Plan, unread bool) {
	return q.read(ctx, repo, "plans", func(c config.Config) string { return c.Tasks.PlanLabel }, planLister)
}

// planLister is a source's PlanSource lister, or nil.
func planLister(src TaskSource) lister {
	if ps, ok := src.(PlanSource); ok {
		return ps.PlansWaiting
	}
	return nil
}

// AskedSince returns repo's open issues carrying its question label with
// when the label was added, the longest waiting first (reversed from the
// others), at most maxQuestions, for the Stuck list. unread, the caching and
// the sharing are as for Waiting. Without a question label there are none.
func (q *Questions) AskedSince(ctx context.Context, repo string) (list []Question, unread bool) {
	list, unread = q.read(ctx, repo, "asked", func(c config.Config) string { return c.Tasks.QuestionLabel }, func(src TaskSource) lister {
		if as, ok := src.(AskedSource); ok {
			return as.AskedSince
		}
		return nil
	})
	return list, unread
}

// AskedSinceKept is AskedSince's last answer for repo, without reading
// any source: for callers on a timer-driven path that must not refresh
// it ("Events first"). With no answer kept for the label in force (none
// read yet, or a read under way with none before it), unread is true and
// the list is empty: the next read someone else makes (a page, or an
// event's RefreshAsked) fills it. A kept answer of any age is given: events
// keep it fresh (RefreshAsked, AskedDue), and one that went stale only
// keeps a question listed, which a person clears (#284).
func (q *Questions) AskedSinceKept(repo string) (list []Question, unread bool) {
	cfg, err := q.Router.cfg(repo)
	if err != nil {
		return nil, true
	}
	label := strings.TrimSpace(cfg.Tasks.QuestionLabel)
	if label == "" {
		return nil, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	c, found := q.cache().Get("asked\x00" + strings.ToLower(repo))
	if !found || c.label != label || c.at.IsZero() {
		return nil, true
	}
	return c.list, c.unread
}

// AskedDue says whether repo's kept AskedSince answer is worth reading
// again on any event for the repository: none kept for the label in force,
// or one questionsFor old or more, with no read under way. It reads
// nothing.
func (q *Questions) AskedDue(repo string) bool {
	cfg, err := q.Router.cfg(repo)
	if err != nil {
		return false
	}
	label := strings.TrimSpace(cfg.Tasks.QuestionLabel)
	if label == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	c, found := q.cache().Get("asked\x00" + strings.ToLower(repo))
	switch {
	case !found || c.label != label:
		return true
	case c.reading:
		return false
	}
	return c.at.IsZero() || q.Router.now().Sub(c.at) >= questionsFor
}

// RefreshAsked is AskedSince read again now, whatever the kept answer's
// age: for an event that may have changed the list (the question label
// added or taken off, a comment on an issue carrying it), so the answer
// AskedSinceKept gives follows events, not a timer (#284). The kept
// answer is still given meanwhile. A read already under way is waited
// for first (within ctx), and any that starts meanwhile, as it may have
// started before the event.
func (q *Questions) RefreshAsked(ctx context.Context, repo string) (list []Question, unread bool) {
	key := "asked\x00" + strings.ToLower(repo)
	q.mu.Lock()
	c, found := q.cache().Get(key)
	for found && c.reading && c.done != nil {
		done := c.done
		q.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, true
		}
		q.mu.Lock()
		c, found = q.cache().Get(key)
	}
	if found && !c.reading {
		c.stale = true
		q.cache().Put(key, c)
	}
	q.mu.Unlock()
	return q.AskedSince(ctx, repo)
}

// IdeaLabel is the label of idea issues (launch design, "A ready-made
// team" part 4): a fixed name, compared as GitHub compares label names.
const IdeaLabel = "idea"

// Ideas returns repo's idea issues waiting for the planner to decide them
// (launch design, "A ready-made team" part 4, "Planner starts for
// ideas"): those whose IdeaLabel was last added by an account with write
// access (an issue opened with the label counts as added by whoever
// opened it), with when it was added, newest first, at most maxQuestions.
// They are read through the task sources' PlanSource, as plans are. Only
// with the ideas setting at decide and the planner at all; otherwise there
// are none and nothing is read. unread, the caching and the sharing are as
// for Waiting.
func (q *Questions) Ideas(ctx context.Context, repo string) (list []Plan, unread bool) {
	return q.read(ctx, repo, "ideas", ideaLabel, planLister)
}

// ideaLabel is IdeaLabel while c lets the planner decide ideas (ideas at
// decide, planner at all), else "" (none).
func ideaLabel(c config.Config) string {
	if c.IdeasLevel() != config.IdeasDecide || config.PlannerRank(c.PlannerLevel()) < config.PlannerRank(config.PlannerAll) {
		return ""
	}
	return IdeaLabel
}

// lister reads one source's questions or plans for a label.
type lister func(ctx context.Context, repo, label string) ([]Question, error)

// read is Waiting, Plans and Ideas: kind names the list ("questions",
// "plans" or "ideas"),
// labelOf picks its label from the settings, and listerOf gives a source's
// lister (nil: the source has no such list).
func (q *Questions) read(ctx context.Context, repo, kind string, labelOf func(config.Config) string, listerOf func(TaskSource) lister) (list []Question, unread bool) {
	r := q.Router
	cfg, err := r.cfg(repo)
	if err != nil {
		return nil, true // the settings can't be read: can't tell
	}
	label := strings.TrimSpace(labelOf(cfg))
	if label == "" {
		return nil, false
	}
	var (
		srcs []lister
		keys []string // asked: each one's sourceKey, "" when two share it
	)
	for _, src := range r.sources(repo, cfg) {
		if l := listerOf(src); l != nil {
			srcs = append(srcs, l)
			if kind == "asked" {
				keys = append(keys, sourceKey(src))
			}
		}
	}
	if len(srcs) == 0 {
		return nil, false
	}
	keys = uniqueKeys(keys)
	key := kind + "\x00" + strings.ToLower(repo)
	now := r.now()
	q.mu.Lock()
	c, found := q.cache().Get(key)
	found = found && c.label == label
	if found && c.reading {
		if !c.unread || c.done == nil {
			// The last answer is a real one (or nobody can be waited on): use it.
			q.mu.Unlock()
			return c.list, c.unread
		}
		// Cold: no answer yet, so wait for the read under way, under this
		// caller's own ctx.
		done := c.done
		q.mu.Unlock()
		select {
		case <-done:
			q.mu.Lock()
			c, _ = q.cache().Get(key)
			q.mu.Unlock()
			if c.label == label && !c.reading {
				return c.list, c.unread
			}
		case <-ctx.Done():
		}
		return nil, true // gave up waiting: can't tell, and not kept
	}
	if found && !c.stale && !now.Before(c.at) && now.Sub(c.at) < questionsFor {
		q.mu.Unlock()
		return c.list, c.unread
	}
	// The last answer for this label of each source, kept by a failed
	// read of the questions waiting for an answer (asked): one failed
	// refresh mustn't drop that source's questions from recovery (#284),
	// nor keep another source's old ones in place of its fresh ones (#297).
	prev, hasPrev := c, found && kind == "asked" && !c.at.IsZero()
	if !found {
		// Nothing to answer with while this read runs: can't tell.
		c = questionsRead{label: label, unread: true}
	}
	done := make(chan struct{})
	c.reading, c.done = true, done
	q.cache().Put(key, c)
	q.mu.Unlock()

	// The read runs apart from this caller (its own time limit), so a caller
	// that gives up doesn't leave the others with "unread", and its answer
	// is kept either way.
	var (
		got2     []Question
		unr      bool
		bySource map[string][]Question // asked from several sources only
		sole     string                // asked from one source: its key
		stored   bool                  // set before done is closed
	)
	switch {
	case kind == "asked" && len(srcs) == 1:
		sole = keys[0]
	case kind == "asked":
		bySource = make(map[string][]Question, len(srcs))
	}
	go func() {
		defer func() {
			if !stored {
				// The read didn't finish (a source panicked): clear the flag
				// so the next call reads again rather than keeping this answer.
				recover()
				q.mu.Lock()
				if cur, ok := q.cache().Get(key); ok && cur.reading {
					cur.reading, cur.done = false, nil
					q.cache().Put(key, cur)
				}
				q.mu.Unlock()
			}
			close(done)
		}()
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionsReadFor)
		defer cancel()
		for i, read := range srcs {
			got, err := read(rctx, repo, label)
			if err != nil {
				// Kept like a list for questionsFor, so this warns as rarely.
				r.logger().Warn(kind+" waiting for the planner: couldn't read them; the planner isn't started for them until they can be read", "repo", repo, "label", label, "err", err)
				unr = true
				old, ok := prev.answerOf(keys, i)
				if !ok || !hasPrev {
					continue
				}
				got = old // this source's last answer, still unread
			}
			if bySource != nil && keys[i] != "" {
				bySource[keys[i]] = got
			}
			got2 = append(got2, got...)
		}
		slices.SortStableFunc(got2, func(a, b Question) int { return b.At.Compare(a.At) })
		got2 = got2[:min(len(got2), maxQuestions):min(len(got2), maxQuestions)]
		q.mu.Lock()
		q.cache().Put(key, questionsRead{at: now, label: label, list: got2, unread: unr, bySource: bySource, sole: sole})
		stored = true
		q.mu.Unlock()
	}()
	select {
	case <-done:
		if !stored {
			return nil, true
		}
		return got2, unr
	case <-ctx.Done():
		return nil, true // gave up waiting: the read goes on and is kept
	}
}

// sourceKey names a task source for a list kept per source: its kind and
// its name, never its place among the sources, which moves when one is
// turned on or off.
func sourceKey(src TaskSource) string { return fmt.Sprintf("%T/%s", src, src.Name()) }

// uniqueKeys is keys with every key that more than one source gives made
// "": such sources can't be told apart, so none of them falls back on a
// kept answer (fail closed).
func uniqueKeys(keys []string) []string {
	seen := make(map[string]int, len(keys))
	for _, k := range keys {
		seen[k]++
	}
	for i, k := range keys {
		if seen[k] > 1 {
			keys[i] = ""
		}
	}
	return keys
}

// answerOf is c's kept answer of the source keys[i]: from bySource, or the
// whole list when that source was c's only one; ok false for none (or a
// source that can't be told apart).
func (c questionsRead) answerOf(keys []string, i int) (list []Question, ok bool) {
	if i >= len(keys) || keys[i] == "" {
		return nil, false
	}
	if list, ok := c.bySource[keys[i]]; ok {
		return list, true
	}
	if c.sole != "" && c.sole == keys[i] {
		return c.list, true
	}
	return nil, false
}

// Forget drops repo's kept lists, so the next read asks the sources again
// (after a person changed what they say, e.g. removed the question label).
func (q *Questions) Forget(repo string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, kind := range []string{"questions", "plans", "ideas", "asked"} {
		q.cache().Delete(kind + "\x00" + strings.ToLower(repo))
	}
}
