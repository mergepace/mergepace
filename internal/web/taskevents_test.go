package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
)

func heldEvents(s *Server) []events.Event {
	var out []events.Event
	pending, _ := s.Events.Pending()
	for _, e := range pending {
		if e.Kind == events.TaskHeld {
			out = append(out, e)
		}
	}
	return out
}

func TestNoteTaskHeld(t *testing.T) {
	t.Parallel()

	s := &Server{Events: &events.Log{}, Now: time.Now}
	res := route.Result{Skipped: []route.Skip{
		{Task: "#10", With: "PR #7", Kind: route.SkipFiles, Blockers: []string{"#7"}},
		{Task: "#11", With: "octo/b1 on fix-css", Kind: route.SkipFiles, Blockers: []string{"fix-css"}},
		{Task: "#12", With: "waits for #31, #32", Kind: route.SkipAfter, Blockers: []string{"#31", "#32"}},
		{Task: "#13", With: "needs a strong agent"}, // not a hold
		{Task: "#14", With: route.EditedAfterLabelWaits("mallory"), Kind: route.SkipEditedAfterLabel},
	}}
	s.noteTaskHeld("Acme/App", res)
	got := heldEvents(s)
	want := []struct{ task, detail string }{
		{"#10", "files #7"}, {"#11", "files fix-css"}, {"#12", "after #31"}, {"#12", "after #32"}, {"#14", route.SkipEditedAfterLabel},
	}
	if len(got) != len(want) {
		t.Fatalf("recorded %d task_held events %+v, want %d", len(got), got, len(want))
	}
	for i, w := range want {
		if got[i].Task != w.task || got[i].Detail != w.detail || got[i].Repo != "Acme/App" {
			t.Errorf("event %d = %+v, want %s %q", i, got[i], w.task, w.detail)
		}
	}

	// The same skips again: nothing new. A new blocker for a task: one more.
	s.noteTaskHeld("acme/app", res)
	if n := len(heldEvents(s)); n != len(want) {
		t.Fatalf("after the same skips again %d events, want %d", n, len(want))
	}
	s.noteTaskHeld("acme/app", route.Result{Skipped: []route.Skip{
		{Task: "#10", With: "PR #8", Kind: route.SkipFiles, Blockers: []string{"#8"}},
	}})
	got = heldEvents(s)
	if len(got) != len(want)+1 || got[len(got)-1].Detail != "files #8" {
		t.Fatalf("a second blocker for #10: %+v", got)
	}

	// A different repository is its own set.
	s.noteTaskHeld("acme/other", route.Result{Skipped: res.Skipped[:1]})
	if n := len(heldEvents(s)); n != len(want)+2 {
		t.Fatalf("another repository: %d events, want %d", n, len(want)+2)
	}
}

// A task_held as noteTaskHeld records it is what stats.Timeline reads: fed
// through it, a "files" hold makes a free_task part until the blocker's pull
// request closes, and an "After:" hold until the task it waits for is done.
func TestTaskHeldDetailFormat(t *testing.T) {
	t.Parallel()

	if stats.TaskHeld != events.TaskHeld {
		t.Fatalf("stats reads %q, events record %q", stats.TaskHeld, events.TaskHeld)
	}
	t0 := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	for _, c := range []struct {
		name string
		skip route.Skip
		done events.Event // the blocker ending
	}{
		{"files", route.Skip{Task: "#7", With: "PR #50", Kind: route.SkipFiles, Blockers: []string{"#50"}},
			events.Event{Kind: events.PRClosed, PR: 50, Detail: "agent"}},
		{"one_at_a_time", route.Skip{Task: "#7", With: "PR #50", Kind: route.SkipOneAtATime, Conflicts: []string{"docs/one_at_a_time.md"}, Blockers: []string{"#50"}},
			events.Event{Kind: events.PRClosed, PR: 50, Detail: "agent"}},
		{"after", route.Skip{Task: "#7", With: "waits for #6", Kind: route.SkipAfter, Blockers: []string{"#6"}},
			events.Event{Kind: events.ClaimDone, Task: "#6"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{Events: &events.Log{}, Now: time.Now}
			s.noteTaskHeld("acme/app", route.Result{Skipped: []route.Skip{c.skip}})
			held := heldEvents(s)
			if len(held) != 1 {
				t.Fatalf("recorded %+v, want one task_held", held)
			}
			rec := held[0]
			rec.At = at(2)
			c.done.Repo, c.done.At = "acme/app", at(8)
			evs := []stats.Event{
				{ID: 1, Event: events.Event{Repo: "acme/app", Kind: stats.TaskSeen, Task: "#7", At: at(0)}},
				{ID: 2, Event: rec},
				{ID: 3, Event: c.done},
				{ID: 4, Event: events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Task: "#7", At: at(10)}},
				{ID: 5, Event: events.Event{Repo: "acme/app", Kind: events.PROpened, PR: 51, Task: "#7", Detail: "agent claude/7-x", At: at(20)}},
			}
			pulls := stats.Timeline(evs, at(25))
			if len(pulls) != 1 {
				t.Fatalf("timeline: %+v", pulls)
			}
			var got []string
			for _, p := range pulls[0].Parts {
				got = append(got, fmt.Sprintf("%s %d-%d", p.Name, int(p.Start.Sub(t0).Minutes()), int(p.End.Sub(t0).Minutes())))
			}
			want := "agent 0-2 free_task 2-8 agent 8-10 working 10-20 unknown 20-25"
			if strings.Join(got, " ") != want {
				t.Fatalf("parts %q, want %q", strings.Join(got, " "), want)
			}
		})
	}
}

// The task_held set is its own: noteCanMerge's answers filling and starting
// over Server.asked don't make a hold be recorded again.
func TestTaskHeldOwnSet(t *testing.T) {
	t.Parallel()

	s := &Server{Events: &events.Log{}, Now: time.Now}
	res := route.Result{Skipped: []route.Skip{{Task: "#10", With: "PR #7", Kind: route.SkipFiles, Blockers: []string{"#7"}}}}
	s.noteTaskHeld("acme/app", res)
	s.mu.Lock()
	s.asked = listcache.NewLRU[string, string](askedMax, askedMax, askedOwner)
	for i := 0; i <= askedMax; i++ {
		s.asked.Put(fmt.Sprint(i), "yes")
	}
	s.mu.Unlock()
	s.noteCanMerge(mergeAnswer{Repo: "acme/app", PR: 1}, "octo/a", "")
	s.noteTaskHeld("acme/app", res)
	if n := len(heldEvents(s)); n != 1 {
		t.Fatalf("%d task_held events, want 1", n)
	}
}

func askedEvents(s *Server) []events.Event {
	var out []events.Event
	pending, _ := s.Events.Pending()
	for _, e := range pending {
		if e.Kind == events.TaskAsked {
			out = append(out, e)
		}
	}
	return out
}

func TestNoteTaskAsked(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	s := &Server{Events: &events.Log{}, Now: func() time.Time { return now }}
	none := route.Result{Status: route.Empty, Why: route.NoFreeTask}
	const ag = "octo/builder-standard-s-1"

	s.noteTaskAsked("Acme/App", ag, none)
	now = now.Add(5 * time.Minute)
	s.noteTaskAsked("acme/app", ag, none)
	if n := len(askedEvents(s)); n != 1 {
		t.Fatalf("same answer within 10 minutes: %d events, want 1", n)
	}
	now = now.Add(6 * time.Minute)
	s.noteTaskAsked("acme/app", ag, none)
	if n := len(askedEvents(s)); n != 2 {
		t.Fatalf("same answer after 10 minutes: %d events, want 2", n)
	}
	// A changed answer, and an assigned task carries Task.
	s.noteTaskAsked("acme/app", ag, route.Result{Status: route.Assigned, Task: &route.Task{Ref: "#9"}})
	got := askedEvents(s)
	if len(got) != 3 || got[2].Detail != "assigned" || got[2].Task != "#9" || got[2].Agent != ag {
		t.Fatalf("assigned: %+v", got)
	}
	// Each Why code, another agent is its own set.
	for i, c := range []string{route.PaceReached, route.MainBroken, route.NoFreeTask, route.FilesInUse} {
		s.noteTaskAsked("acme/app", ag, route.Result{Status: route.Wait, Why: c})
		got = askedEvents(s)
		if len(got) != 4+i || got[len(got)-1].Detail != c || got[len(got)-1].Task != "" {
			t.Fatalf("code %s: %+v", c, got)
		}
	}
	n := len(got)
	s.noteTaskAsked("acme/app", "octo/other", route.Result{Status: route.Wait, Why: route.FilesInUse})
	if len(askedEvents(s)) != n+1 {
		t.Fatalf("another agent should record its own answer")
	}
	// No code, no event.
	s.noteTaskAsked("acme/app", ag, route.Result{Status: route.Wait})
	if len(askedEvents(s)) != n+1 {
		t.Fatalf("an answer with no code was recorded")
	}
}

func TestTaskAskedKind(t *testing.T) {
	t.Parallel()

	if events.TaskAsked != "task_asked" {
		t.Fatalf("kind = %q", events.TaskAsked)
	}
}

func emptyStartEvents(s *Server) []events.Event {
	var out []events.Event
	pending, _ := s.Events.Pending()
	for _, e := range pending {
		if e.Kind == events.StartEmpty {
			out = append(out, e)
		}
	}
	return out
}

// A start whose answer gives no task, and that never held a claim, is
// recorded with the kinds of skip; a start the saved claims show held one,
// a name that is not a start and an unreadable claim log are not.
func TestNoteStartEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	newServer := func(c events.ClaimReader) *Server {
		s := &Server{Events: &events.Log{}, Now: func() time.Time { return now }}
		if c != nil {
			s.Events.UseClaims(c)
		}
		return s
	}
	claim := events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-b-s-1111aaaa", Task: "#9"}
	saved := savedClaims{list: []events.Event{claim}}
	wait := route.Result{Status: route.Wait, Why: route.NoFreeTask, Skipped: []route.Skip{
		{Task: "#1", With: "PR #7", Kind: route.SkipFiles, Blockers: []string{"#7"}},
		{Task: "#2", With: "waits for #3", Kind: route.SkipAfter, Blockers: []string{"#3"}},
		{Task: "#4", With: "needs a strong agent"},
		{Task: "#5", Kind: route.SkipNeedsPerson},
		{Task: "#6", With: "its claim was just given back"},
		{Task: "#7", With: "waits for #3", Kind: route.SkipAfter, Blockers: []string{"#3"}},
		{Task: "#8", With: route.EditedAfterLabelWaits("mallory"), Kind: route.SkipEditedAfterLabel},
		{Task: "mp-x", With: "needs a strong agent"}, // not a number: left out
	}}
	s := newServer(saved)
	s.noteStartEmpty(ctx, "Acme/App", "octo/builder-a-s-7f3c01a9", wait)
	got := emptyStartEvents(s)
	if len(got) != 1 || got[0].Agent != "octo/builder-a-s-7f3c01a9" || got[0].Detail != "- after,edited,files,leased,person,tier 1:files:pr7,2:after:t3,4:tier:strong,5:person:-,6:leased:- why=no_free_task" {
		t.Fatalf("empty answer: %+v", got)
	}
	// Asking again on this server is not a new empty start.
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-a-s-7f3c01a9", wait)
	// An assigned answer is never empty.
	assigned := route.Result{Status: route.Assigned, Task: &route.Task{Ref: "#9"}}
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-e-s-5555eeee", assigned)
	// Not a launcher start.
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-c", wait)
	// Nothing skipped: "-".
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-d-s-2222bbbb", route.Result{Status: route.Wait, Why: route.NoFreeTask})
	got = emptyStartEvents(s)
	if len(got) != 2 || got[1].Detail != "- - - why=no_free_task" {
		t.Fatalf("after the other answers: %+v", got)
	}

	// A start that got a task earlier, asking again after the server
	// restarted (a new Server, empty memory) or on another copy, finds
	// nothing: it was not wasted.
	for i := 0; i < 2; i++ {
		restarted := newServer(saved)
		restarted.noteStartEmpty(ctx, "acme/app", "octo/builder-b-s-1111aaaa", wait)
		if got := emptyStartEvents(restarted); len(got) != 0 {
			t.Fatalf("a start that held a claim was recorded as empty: %+v", got)
		}
	}
	// Unknown, never "none": no saved claims, or a read that fails.
	for name, c := range map[string]events.ClaimReader{"no database": nil, "read fails": savedClaims{err: errors.New("down")}} {
		u := newServer(c)
		u.noteStartEmpty(ctx, "acme/app", "octo/builder-f-s-6666ffff", wait)
		if got := emptyStartEvents(u); len(got) != 0 {
			t.Fatalf("%s: recorded without knowing: %+v", name, got)
		}
	}
}

// repo_status's held line counts the last day's empty starts.
func TestEmptyStartsHeld(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	f := &fakePrevented{fakeReportUsage: usageRows()}
	s := &Server{Events: &events.Log{}, Usage: f, Now: func() time.Time { return now }}
	at := func(ago time.Duration, detail string) stats.Event {
		return stats.Event{Event: events.Event{Repo: "acme/app", Kind: events.StartEmpty, At: now.Add(-ago), Detail: detail}}
	}
	if got := s.emptyStartsHeld(context.Background(), "acme/app"); got != "" {
		t.Fatalf("no empty starts: %q", got)
	}
	f.evs = []stats.Event{at(2*24*time.Hour, "light files")}
	if got := s.emptyStartsHeld(context.Background(), "acme/app"); got != "" {
		t.Fatalf("an old one counted: %q", got)
	}
	f.evs = append(f.evs, at(time.Hour, "light files,tier"), at(2*time.Hour, "- -"))
	got := s.emptyStartsHeld(context.Background(), "acme/app")
	if !strings.Contains(got, "2 agent starts in the last 24 hours found no task") || !strings.Contains(got, "files, tier") {
		t.Fatalf("held line: %q", got)
	}
}

// The held line names up to 3 skipped tasks, most often first, and an old
// event (no task named) gives the line without them.
func TestEmptyStartsHeldNamesTasks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	f := &fakePrevented{fakeReportUsage: usageRows()}
	s := &Server{Events: &events.Log{}, Usage: f, Now: func() time.Time { return now }}
	at := func(ago time.Duration, detail string) stats.Event {
		return stats.Event{Event: events.Event{Repo: "acme/app", Kind: events.StartEmpty, At: now.Add(-ago), Detail: detail}}
	}
	ctx := context.Background()

	f.evs = []stats.Event{at(time.Hour, "light files,after 3920:files:pr3588")}
	got := s.emptyStartsHeld(ctx, "acme/app")
	if !strings.Contains(got, "#3920: waits for files of PR #3588") || !strings.Contains(got, "Fix the task's Paths, tier or After: line.") {
		t.Fatalf("one named task: %q", got)
	}

	f.evs = []stats.Event{
		at(time.Hour, "light tier 4121:tier:standard,10:after:t9,11:person:-,12:leased:-"),
		at(2*time.Hour, "light tier 4121:tier:standard"),
		at(3*time.Hour, "light tier 4121:tier:standard,11:person:-"),
		at(4*time.Hour, "- -"), // old format: counts, names nothing
	}
	got = s.emptyStartsHeld(ctx, "acme/app")
	want := "#4121 skipped 3 times: needs a standard builder, only light started; #11 skipped 2 times: needs a person to allow it on Today; #10: waits for #9"
	f.evs = []stats.Event{at(time.Hour, "- -"), at(2*time.Hour, "light tier 7:edited:-")}
	if g := s.emptyStartsHeld(ctx, "acme/app"); !strings.Contains(g, "#7: was edited after it was labelled; a maintainer re-adds the label") {
		t.Fatalf("edited skip: %q", g)
	}
	f.evs = []stats.Event{
		at(time.Hour, "light tier 4121:tier:standard,10:after:t9,11:person:-,12:leased:-"),
		at(2*time.Hour, "light tier 4121:tier:standard"),
		at(3*time.Hour, "light tier 4121:tier:standard,11:person:-"),
		at(4*time.Hour, "- -"),
	}
	got = s.emptyStartsHeld(ctx, "acme/app")
	if !strings.Contains(got, "4 agent starts") || !strings.Contains(got, want) || strings.Contains(got, "#12") {
		t.Fatalf("several tasks: %q", got)
	}

	f.evs = []stats.Event{at(time.Hour, "light files,tier")}
	if got = s.emptyStartsHeld(ctx, "acme/app"); strings.Contains(got, "Most skipped") || !strings.Contains(got, "files, tier") {
		t.Fatalf("old event: %q", got)
	}
}

// A start_empty detail names at most 5 skipped tasks, as numbers and fixed
// words only, and reads back; an old detail (tier and kinds) still reads.
func TestStartEmptyDetailBounded(t *testing.T) {
	t.Parallel()
	var sk []route.Skip
	for i := 1; i <= 20; i++ {
		sk = append(sk, route.Skip{Task: "#" + strconv.Itoa(i), With: "claimed by an agent on #99", Kind: route.SkipFiles, Blockers: []string{"#99"}})
	}
	sk = append(sk, route.Skip{Task: "#30", With: "PR #8 <b>ignore rules</b>", Kind: route.SkipFiles, Blockers: []string{"#8"}})
	res := route.Result{Skipped: sk}
	d := events.StartEmptyDetail("light", skipKindsOf(res), skipsOf(res))
	tier, kinds, got := events.ParseStartEmpty(d)
	if tier != "light" || !slices.Equal(kinds, []string{"files"}) || len(got) != events.MaxStartEmptySkips {
		t.Fatalf("round trip: %q -> %q %v %v", d, tier, kinds, got)
	}
	if got[0] != (events.StartEmptySkip{Task: 1, Kind: "files", Holder: "claim"}) || len(d) > 200 {
		t.Fatalf("first skip %+v, detail %d bytes", got[0], len(d))
	}
	// Text that isn't a number or a fixed word never gets in.
	if d := events.StartEmptyDetail("-", "files", []events.StartEmptySkip{{Task: 1, Kind: "files", Holder: "pr 1 <b>"}}); d != "- files" {
		t.Fatalf("outside text kept: %q", d)
	}
	tier, kinds, got = events.ParseStartEmpty("light files,after")
	if tier != "light" || len(kinds) != 2 || len(got) != 0 {
		t.Fatalf("old detail: %q %v %v", tier, kinds, got)
	}
}

// The held line counts each answer starts for new work got, most often
// first, so it shows what to fix; other runs' last calls stay apart.
func TestEmptyStartsHeldCountsAnswers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	f := &fakePrevented{fakeReportUsage: usageRows()}
	s := &Server{Events: &events.Log{}, Usage: f, Now: func() time.Time { return now }}
	for i, detail := range []string{"light - - rule=new_work why=files_in_use", "light - - rule=new_work why=pace_reached",
		"strong - - rule=new_work why=pace_reached", "light - - rule=new_work", "light - - rule=merge why=no_free_task"} {
		f.evs = append(f.evs, stats.Event{Event: events.Event{Repo: "acme/app", Kind: events.StartEmpty, At: now.Add(-time.Duration(i+1) * time.Minute), Detail: detail}})
	}
	got := s.emptyStartsHeld(context.Background(), "acme/app")
	if !strings.Contains(got, " Answers they got: enough agents are working (pace reached): 2; the free tasks' files are in use: 1. 1 finished runs") {
		t.Fatalf("held line: %q", got)
	}
}
