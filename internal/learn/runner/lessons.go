package runner

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
)

// Lessons (docs/design/learning/README.md, "Lessons"; #558) go through
// the instruction trials of text.go: a candidate from learn.Candidates is
// a block of fixed text for builders, tried as any added text is, one trial
// at a time per repository (the store keeps one open trial).

// SourceLesson is where a lesson's trial comes from.
const SourceLesson = "lesson"

// LessonSource is a Source that also reads which files the blocking
// findings of recent pull requests name (never what they say). A Source
// without it tries no lessons.
type LessonSource interface {
	TextSource
	// BlockingFindings are the files named by reviewers' blocking findings
	// since the given time, one entry per pull request, newest first.
	BlockingFindings(ctx context.Context, repo string, since time.Time) ([]learn.Finding, error)
	// AgentRules are the repository's rules for agents in force, as one
	// text: a lesson one of them already says isn't tried. An error means
	// no lesson is tried.
	AgentRules(ctx context.Context, repo string) (string, error)
}

// LessonIdea is the lesson to try now, from findings, the role's text was
// (with the rules for agents, as extra) and the repository's saved trials
// (results): the first candidate whose pattern is a plain path, that
// builders' text doesn't already say, that isn't one of the lessons in
// force and that has room under learn.MaxLessons. ok is false when there is
// none. Builders only.
func LessonIdea(was, extra string, findings []learn.Finding, now time.Time) (TextIdea, bool) {
	if !learn.Room(was) {
		return TextIdea{}, false
	}
	have := map[string]bool{}
	for _, p := range learn.InForce(was) {
		have[p] = true
	}
	for _, c := range learn.Candidates(findings, now) {
		if have[c.Pattern] || learn.Restates(was, c.Pattern) || learn.Restates(extra, c.Pattern) {
			continue
		}
		sentence, ok := learn.Sentence(c.Pattern)
		if !ok {
			continue
		}
		return TextIdea{Role: RoleBuilder, Added: sentence, Source: SourceLesson + ":" + c.Pattern, Goal: GoalChangesAsked}, true
	}
	return TextIdea{}, false
}

// LessonsDue are the lessons kept in results whose 90 days are over at now
// and that are still in was: they are tried again, and leave when the
// trial doesn't keep them.
func LessonsDue(was string, results []learn.Trial, now time.Time) []string {
	inForce := map[string]bool{}
	for _, p := range learn.InForce(was) {
		inForce[p] = true
	}
	var due []string
	seen := map[string]bool{}
	for _, t := range results {
		if t.State != stateKept || !IsText(t) || t.Source == "" || !strings.HasPrefix(t.Source, SourceLesson+":") {
			continue
		}
		p, ok := learn.PatternOf(textOf(t.New))
		if !ok || !inForce[p] || seen[p] {
			continue
		}
		seen[p] = true
		if learn.AgainDue(t.Ends.Add(WatchFor), now) {
			due = append(due, p)
		}
	}
	return due
}

// startLesson starts the trial of the next lesson for repo, when try is in
// force and offered and a lesson passes LessonIdea and wasn't tried in the
// last NotAgainFor. ok is false when no trial was started.
func (r *Runner) startLesson(ctx context.Context, repo string, now time.Time) (time.Time, bool, error) {
	src, ok := r.Source.(LessonSource)
	if !ok {
		return time.Time{}, false, nil
	}
	f, err := src.TextFacts(ctx, repo, RoleBuilder, now)
	if err != nil || !AllowsText(f) {
		return time.Time{}, false, err
	}
	findings, err := src.BlockingFindings(ctx, repo, now.Add(-learn.LessonDays*day))
	if err != nil {
		return time.Time{}, false, err
	}
	rules, err := src.AgentRules(ctx, repo)
	if err != nil {
		return time.Time{}, false, err
	}
	for len(findings) > 0 {
		idea, ok := LessonIdea(f.Was, rules, findings, now)
		if !ok {
			return time.Time{}, false, nil
		}
		t, err := NewTextTrial(repo, idea, f, r.seed(), now)
		if err != nil {
			return time.Time{}, false, nil
		}
		tried, err := r.Store.TriedSince(ctx, repo, t.ChangeKey, now.Add(-NotAgainFor))
		if err != nil {
			return time.Time{}, false, err
		}
		if !tried {
			next, err := r.start(ctx, repo, t, now)
			return next, err == nil, err
		}
		// Tried lately: leave that pattern out and look at the next one.
		p := strings.TrimPrefix(idea.Source, SourceLesson+":")
		findings = without(findings, p)
	}
	return time.Time{}, false, nil
}

// without is findings with pattern left out of every entry.
func without(findings []learn.Finding, pattern string) []learn.Finding {
	out := make([]learn.Finding, 0, len(findings))
	for _, f := range findings {
		g := f
		g.Paths = nil
		for _, p := range f.Paths {
			if p != pattern {
				g.Paths = append(g.Paths, p)
			}
		}
		out = append(out, g)
	}
	return out
}
