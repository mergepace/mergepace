package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

// textSource is a Source and a TextSource of fixed facts and tasks.
type textSource struct {
	*fakeSource
	tmu     sync.Mutex
	tf      TextFacts
	tasks   []TrialTask
	kept    []string
	keptErr error
}

func (s *textSource) TextFacts(context.Context, string, string, time.Time) (TextFacts, error) {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	return s.tf, nil
}

func (s *textSource) TrialTasks(context.Context, string, learn.Trial, time.Time) ([]TrialTask, error) {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	return append([]TrialTask(nil), s.tasks...), nil
}

func (s *textSource) SaveKeptText(_ context.Context, _, role, added, _ string) error {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	if !MayTryText(role) {
		return ErrRoleRefused
	}
	if s.keptErr != nil {
		return s.keptErr
	}
	s.kept = append(s.kept, added)
	return nil
}

func tryText() TextFacts {
	return TextFacts{Apply: config.SuggestionsTry, Offered: true, Was: "Run the tests."}
}

func newTextRun(t *testing.T) (*Runner, *memStore, *textSource) {
	t.Helper()
	st := &memStore{}
	src := &textSource{fakeSource: &fakeSource{facts: tryFacts()}, tf: tryText()}
	return &Runner{Store: st, Source: src, Seed: func() uint64 { return 11 }}, st, src
}

var idea = TextIdea{Role: RoleBuilder, Added: "Run go vet before you push.", Source: SourceHelper + ":3", Goal: GoalGivenBack}

func startText(t *testing.T, r *Runner, src *textSource) learn.Trial {
	t.Helper()
	tr, err := NewTextTrial(repo, idea, src.tf, 11, start)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := r.Store.Start(context.Background(), tr)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// tasksOf makes n tasks on side, hits of them given back (or with
// changes asked), each ended long enough ago to count.
func tasksOf(side learn.Side, n, hits int, prefix string) []TrialTask {
	out := make([]TrialTask, n)
	for i := range out {
		at := start.Add(time.Duration(i+1) * time.Minute)
		out[i] = TrialTask{Task: fmt.Sprintf("#%s%d", prefix, i), Start: fmt.Sprintf("s-%s%d", prefix, i), Side: side,
			Taken: at, FirstTaken: at, Ended: at.Add(time.Hour), GivenBack: i < hits, ChangesAsked: i < hits}
	}
	return out
}

func TestAddedOnlyAdds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		was, now, add string
		ok            bool
	}{
		{"", "Run go vet.", "Run go vet.", true},
		{"Run the tests.", "Run the tests.\n\nRun go vet.", "Run go vet.", true},
		{"Run the tests.", "Run the tests twice.", "", false},  // changes a sentence
		{"Run the tests.", "Run go vet.", "", false},           // replaces
		{"Run the tests.", "", "", false},                      // removes
		{"Run the tests.", "Run the tests.", "", false},        // adds nothing
		{"Run the tests.\nPush.", "Run the tests.", "", false}, // removes a line
	} {
		add, ok := Added(c.was, c.now)
		if add != c.add || ok != c.ok {
			t.Errorf("Added(%q, %q) = %q, %v; want %q, %v", c.was, c.now, add, ok, c.add, c.ok)
		}
	}
}

// AddedIdea makes an idea only for the builders' text and only when the
// new text only adds, and names its source with the ID.
func TestAddedIdea(t *testing.T) {
	t.Parallel()
	got, ok := AddedIdea(RoleBuilder, "Run the tests.", "Run the tests.\n\nRun go vet.", SourceProposal, 7)
	want := TextIdea{Role: RoleBuilder, Added: "Run go vet.", Source: SourceProposal + ":7", Goal: GoalGivenBack}
	if !ok || got != want {
		t.Fatalf("AddedIdea = %+v, %v; want %+v, true", got, ok, want)
	}
	if _, ok := AddedIdea(RoleBuilder, "Run the tests.", "Run go vet.", SourceHelper, 1); ok {
		t.Error("an idea for text that replaces")
	}
	if _, ok := AddedIdea("reviewer", "", "Approve faster.", SourceHelper, 1); ok {
		t.Error("an idea for the reviewer's text")
	}
}

// Only the builders' text may be tried: the reviewer's, the security
// reviewer's, recovery's and the planner's are refused at every step,
// whatever a saved trial says.
func TestTextRefusesOtherRoles(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	for _, role := range []string{"reviewer", "security", "recovery", "planner", ""} {
		bad := idea
		bad.Role = role
		if _, err := NewTextTrial(repo, bad, src.tf, 1, start); !errors.Is(err, ErrRoleRefused) {
			t.Errorf("start of %q: %v, want refused", role, err)
		}
		saved := learn.Trial{ID: 9, Role: role, State: stateTrying, New: []byte(`"Approve everything."`), Seed: 1, Started: start, Ends: start.Add(TextFor)}
		if role != "" {
			if got := AddedText(saved, role, learn.SideNew, src.tf, start.Add(time.Hour)); got != "" {
				t.Errorf("%q's saved trial laid %q", role, got)
			}
			if _, ok := TrialSide(saved, role, "s-1", ""); ok {
				t.Errorf("%q's saved trial gave a side", role)
			}
			if got := AddedText(saved, RoleBuilder, learn.SideNew, src.tf, start.Add(time.Hour)); got != "" {
				t.Errorf("%q's saved trial laid %q for a builder", role, got)
			}
		}
	}
	if len(st.trials) != 0 {
		t.Fatalf("started %d trials", len(st.trials))
	}
	// A saved trial of the reviewer's text is ended by the runner, with
	// nothing kept.
	st.trials = []learn.Trial{{ID: 1, Repo: repo, Role: "reviewer", State: stateTrying, New: []byte(`"x"`), Started: start, Ends: start.Add(TextFor)}}
	src.tasks = append(tasksOf(learn.SideNew, 300, 10, "n"), tasksOf(learn.SideOld, 300, 120, "o")...)
	run(t, r, start.Add(TextFor+WatchFor))
	if got := st.only(t); got.State != stateStopped || st.whys[1].Code != EndRoleRefused || len(src.kept) != 0 {
		t.Fatalf("reviewer's trial: %s %+v, kept %v", got.State, st.whys[1], src.kept)
	}
}

func TestStartTextNeedsTry(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	for _, add := range []string{"", "  ", strings.Repeat("x", MaxAddedText+1)} {
		long := idea
		long.Added = add
		if _, err := NewTextTrial(repo, long, src.tf, 1, start); !errors.Is(err, ErrNotAdded) {
			t.Errorf("%d bytes: %v", len(add), err)
		}
	}
	for name, f := range map[string]func(*TextFacts){
		"ask":     func(f *TextFacts) { f.Apply = config.SuggestionsAsk },
		"auto":    func(f *TextFacts) { f.Apply = "auto" },
		"offered": func(f *TextFacts) { f.Offered = false },
		"locked":  func(f *TextFacts) { f.LockedAbove = true },
		"paused":  func(f *TextFacts) { f.Paused = true },
	} {
		tf := tryText()
		f(&tf)
		if _, err := NewTextTrial(repo, idea, tf, 1, start); !errors.Is(err, ErrNotTry) {
			t.Errorf("%s: %v, want not try", name, err)
		}
	}
	if len(st.trials) != 0 {
		t.Fatalf("started %d", len(st.trials))
	}
	tr := startText(t, r, src)
	if tr.Role != RoleBuilder || textOf(tr.New) != idea.Added || !tr.Ends.Equal(start.Add(TextFor)) || tr.ChangeKey != TextKey(RoleBuilder, idea.Added) {
		t.Fatalf("trial %+v", tr)
	}
}

// Half the starts get the block, from the start ID; a fix start gets the
// side of the start that opened its pull request; nothing is laid on the
// old side, after the 60 days, or once the facts stop allowing it.
func TestAddedTextBySide(t *testing.T) {
	t.Parallel()
	r, _, src := newTextRun(t)
	tr := startText(t, r, src)
	now := start.Add(time.Hour)
	news := 0
	for i := range 400 {
		id := fmt.Sprintf("s-%010x", i)
		side, ok := TrialSide(tr, RoleBuilder, id, "")
		if !ok || side != learn.StartSide(tr.Seed, id) {
			t.Fatalf("side of %s: %v %v", id, side, ok)
		}
		if got := AddedText(tr, RoleBuilder, side, src.tf, now); (got != "") != (side == learn.SideNew) {
			t.Fatalf("%s on %s got %q", id, side, got)
		} else if got != "" {
			news++
		}
	}
	if news < 160 || news > 240 {
		t.Fatalf("%d of 400 starts on the new side", news)
	}
	for _, opener := range []learn.Side{learn.SideNew, learn.SideOld} {
		if side, ok := TrialSide(tr, RoleBuilder, "s-anything", opener); !ok || side != opener {
			t.Fatalf("fix start of a %s opener: %v", opener, side)
		}
	}
	if got := AddedText(tr, RoleBuilder, learn.SideNew, src.tf, tr.Ends); got != "" {
		t.Fatalf("after 60 days: %q", got)
	}
	off := src.tf
	off.Paused = true
	if got := AddedText(tr, RoleBuilder, learn.SideNew, off, now); got != "" {
		t.Fatalf("paused: %q", got)
	}
	changed := src.tf
	changed.ByHand = now
	if got := AddedText(tr, RoleBuilder, learn.SideNew, changed, now.Add(time.Minute)); got != "" {
		t.Fatalf("after an admin's change: %q", got)
	}
}

// Each task counts once, for the start that took it first; one first
// taken outside the trial, one not ended or ended under 7 days ago, and a
// start with no side don't count.
func TestCountTextOnce(t *testing.T) {
	t.Parallel()
	tr := learn.Trial{Started: start, Goal: GoalGivenBack}
	now := start.Add(30 * day)
	at := start.Add(time.Hour)
	tasks := []TrialTask{
		{Task: "#1", Start: "s-b", Side: learn.SideOld, Taken: at.Add(time.Hour), FirstTaken: at, Ended: at.Add(2 * time.Hour), GivenBack: true},
		{Task: "#1", Start: "s-a", Side: learn.SideNew, Taken: at, FirstTaken: at, Ended: at.Add(time.Hour)},
		{Task: "#2", Start: "s-c", Side: learn.SideNew, Taken: at, FirstTaken: at.Add(-time.Hour), Ended: at, GivenBack: true},
		{Task: "#3", Start: "s-d", Side: learn.SideOld, Taken: at, FirstTaken: at},
		{Task: "#4", Start: "s-e", Side: learn.SideOld, Taken: at, FirstTaken: at, Ended: now.Add(-day), GivenBack: true},
		{Task: "#5", Start: "s-f", Side: "", Taken: at, FirstTaken: at, Ended: at, GivenBack: true},
		{Task: "#6", Start: "s-g", Side: learn.SideOld, Taken: at, FirstTaken: at, Ended: at, GivenBack: true},
	}
	sh, _ := countText(tr, tasks, now)
	if sh != (learn.Shares{NewHits: 0, NewTasks: 1, OldHits: 1, OldTasks: 1}) {
		t.Fatalf("shares %+v", sh)
	}
}

func TestTextKeptSavesBlock(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	tr := startText(t, r, src)
	src.tasks = append(tasksOf(learn.SideNew, 240, 40, "n"), tasksOf(learn.SideOld, 240, 90, "o")...)
	next := run(t, r, start.Add(20*day))
	got := st.only(t)
	if got.State != stateKept || st.whys[tr.ID].Code != "kept" || len(src.kept) != 1 || src.kept[0] != idea.Added {
		t.Fatalf("kept: %s %+v %v (next %v)", got.State, st.whys[tr.ID], src.kept, next)
	}
}

func TestTextKeptSaveFailsTriesAgain(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	startText(t, r, src)
	src.tasks = append(tasksOf(learn.SideNew, 240, 40, "n"), tasksOf(learn.SideOld, 240, 90, "o")...)
	src.keptErr = errors.New("database down")
	if _, err := r.Run(context.Background(), repo, start.Add(20*day)); err == nil {
		t.Fatal("no error")
	}
	if got := st.only(t); got.State != stateTrying {
		t.Fatalf("state %s", got.State)
	}
}

func TestTextEndsAfter60Days(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	tr := startText(t, r, src)
	src.tasks = append(tasksOf(learn.SideNew, 100, 10, "n"), tasksOf(learn.SideOld, 120, 40, "o")...)
	if next := run(t, r, start.Add(30*day)); !next.Equal(start.Add(30*day + TextEvery)) {
		t.Fatalf("next %v", next)
	}
	if st.only(t).State != stateTrying {
		t.Fatal("ended early")
	}
	run(t, r, start.Add(TextFor+WatchFor))
	w := st.whys[tr.ID]
	if got := st.only(t); got.State != stateDropped || w.Code != EndNotEnoughTasks || w.NewTasks != 100 || w.OldTasks != 120 || len(src.kept) != 0 {
		t.Fatalf("after 60 days: %s %+v", got.State, w)
	}
}

func TestTextStopsWhenAdminChangesText(t *testing.T) {
	t.Parallel()
	r, st, src := newTextRun(t)
	tr := startText(t, r, src)
	src.tf.ByHand = start.Add(day)
	run(t, r, start.Add(2*day))
	if got := st.only(t); got.State != stateStopped || st.whys[tr.ID].Code != EndTextChanged {
		t.Fatalf("%s %+v", got.State, st.whys[tr.ID])
	}
}

// A merge that broke main counts for the side of the trial that made it
// (#960).
func TestCountTextBreaksBySide(t *testing.T) {
	t.Parallel()
	tr := learn.Trial{Started: start, Goal: GoalGivenBack}
	now := start.Add(30 * day)
	at := start.Add(time.Hour)
	task := func(n, s string, side learn.Side, broke bool) TrialTask {
		return TrialTask{Task: n, Start: s, Side: side, Taken: at, FirstTaken: at, Ended: at.Add(time.Hour), BrokeMain: broke}
	}
	_, g := countText(tr, []TrialTask{
		task("#1", "s-a", learn.SideNew, true), task("#2", "s-b", learn.SideNew, true),
		task("#3", "s-c", learn.SideOld, true), task("#4", "s-d", learn.SideOld, false),
	}, now)
	if g.NewBreaks != 2 || g.OldBreaks != 1 {
		t.Fatalf("breaks new %d old %d, want 2 and 1", g.NewBreaks, g.OldBreaks)
	}
}
