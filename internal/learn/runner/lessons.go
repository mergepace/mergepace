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
// findings of recent pull requests name (never what they say) and which
// files the repository is known to have. A Source without it tries no
// lessons. Every read is of saved data, never the code host.
type LessonSource interface {
	TextSource
	// BlockingFindings are the file patterns named by reviewers' blocking
	// findings since the given time, one entry per pull request, newest
	// first.
	BlockingFindings(ctx context.Context, repo string, since time.Time) ([]learn.Finding, error)
	// KnownFiles are the files Mergepace saved for the repository's pull
	// requests: only their folders can become a lesson. None means no
	// lesson.
	KnownFiles(ctx context.Context, repo string) ([]string, error)
	// AgentRules are the repository's rules for agents in force, as one
	// text: a lesson one of them already says isn't tried. An error means
	// no lesson is tried.
	AgentRules(ctx context.Context, repo string) (string, error)
}

// LessonIdea is the lesson to try now, from findings, the folders known
// (learn.KnownFolders), the role's text was and the rules for agents
// (extra): the first candidate (learn.Candidates) that builders' text
// doesn't already say, that isn't one of the lessons in force and that has
// room under learn.MaxLessons. ok is false when there is none. Builders
// only.
func LessonIdea(was, extra string, findings []learn.Finding, known map[string]bool, now time.Time) (TextIdea, bool) {
	if !learn.Room(was) {
		return TextIdea{}, false
	}
	have := map[string]bool{}
	for _, p := range learn.InForce(was) {
		have[p] = true
	}
	for _, c := range learn.Candidates(findings, known, now) {
		if have[c.Folder] || learn.Restates(was, c.Folder) || learn.Restates(extra, c.Folder) {
			continue
		}
		sentence, ok := learn.Sentence(c.Folder)
		if !ok {
			continue
		}
		return TextIdea{Role: RoleBuilder, Added: sentence, Source: SourceLesson + ":" + c.Folder, Goal: GoalChangesAsked}, true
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
// last NotAgainFor. ok is false when no trial was started; a read that
// fails starts none.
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
	if len(findings) == 0 {
		return time.Time{}, false, nil
	}
	files, err := src.KnownFiles(ctx, repo)
	if err != nil {
		return time.Time{}, false, err
	}
	known := learn.KnownFolders(files)
	if len(known) == 0 {
		return time.Time{}, false, nil
	}
	rules, err := src.AgentRules(ctx, repo)
	if err != nil {
		return time.Time{}, false, err
	}
	for len(findings) > 0 {
		idea, ok := LessonIdea(f.Was, rules, findings, known, now)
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
		// Tried lately: leave that folder out and look at the next one.
		dir := strings.TrimPrefix(idea.Source, SourceLesson+":")
		findings = without(findings, dir)
	}
	return time.Time{}, false, nil
}

// without is findings with every pattern in folder dir left out.
func without(findings []learn.Finding, dir string) []learn.Finding {
	out := make([]learn.Finding, 0, len(findings))
	for _, f := range findings {
		g := f
		g.Patterns = nil
		for _, p := range f.Patterns {
			if d, ok := learn.FolderOf(p); !ok || d != dir {
				g.Patterns = append(g.Patterns, p)
			}
		}
		out = append(out, g)
	}
	return out
}
