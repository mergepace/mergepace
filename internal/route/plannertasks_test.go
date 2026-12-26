package route

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

const selfBot = "mergepace-app[bot]"

// plannerFake is a PlannerTaskStore in memory, keyed by start and title;
// calls lists what was called, in order.
type plannerFake struct {
	mu      sync.Mutex
	rows    map[string]PlannerTask // start + "\x00" + title → row
	err     error                  // every call fails with it
	refErr  error                  // SetPlannerTaskRef fails with it
	saveErr error                  // SavePlannerTask fails with it
	calls   []string
}

func (f *plannerFake) PlannerTasks(_ context.Context, _ string, refs []string) (map[string]PlannerTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]PlannerTask{}
	for _, p := range f.rows {
		for _, r := range refs {
			if p.Ref == r {
				out[r] = p
			}
		}
	}
	return out, nil
}

func (f *plannerFake) SavePlannerTask(_ context.Context, _, start, title, key string, _ time.Time) (PlannerTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "save")
	if f.err != nil {
		return PlannerTask{}, f.err
	}
	if f.saveErr != nil {
		return PlannerTask{}, f.saveErr
	}
	if f.rows == nil {
		f.rows = map[string]PlannerTask{}
	}
	k := start + "\x00" + title
	if p, ok := f.rows[k]; ok {
		if p.Key != key {
			return p, ErrPlannerTitleTaken
		}
		return p, nil
	}
	p := PlannerTask{Start: start, Role: plannerRole, Title: title, Key: key}
	f.rows[k] = p
	return p, nil
}

func (f *plannerFake) SetPlannerTaskRef(_ context.Context, _, start, title, ref string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "ref "+ref)
	if f.refErr != nil {
		return f.refErr
	}
	k := start + "\x00" + title
	p, ok := f.rows[k]
	if !ok {
		return errors.New("no row")
	}
	p.Ref = ref
	f.rows[k] = p
	return nil
}

func (f *plannerFake) EditPlannerTaskText(_ context.Context, _, ref, oldKey, newKey string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "rehash")
	if f.err != nil {
		return false, f.err
	}
	for k, p := range f.rows {
		if p.Ref == ref && p.Key == oldKey {
			p.Key = newKey
			f.rows[k] = p
			return true, nil
		}
	}
	return false, nil
}

// written is a row saying Mergepace wrote ref with text body for planner
// start s-a1.
func written(ref, body string) *plannerFake {
	return &plannerFake{rows: map[string]PlannerTask{"s-a1\x00T": {Start: "s-a1", Role: plannerRole, Title: "T", Key: TextKey(body), Ref: ref}}}
}

// plannerIssues is GitHubIssues over one issue, #70, opened by author with
// body, whose task label adder added; planner rows from st.
func plannerIssues(author, adder, body string, st PlannerTaskStore) (GitHubIssues, *appLabelFake) {
	src := newAppLabelFake(adder)
	src.issues[0].User.Login = author
	src.issues[0].Body = body
	return GitHubIssues{Src: src, Writers: &WriterCache{}, Label: func(string) string { return "agent-ready" },
		Approvals: &textsFake{rows: map[string]TaskText{}}, Planner: st,
		Self: func(context.Context) string { return selfBot }}, src
}

// A task Mergepace's own account opened and labelled for a planner start
// counts while its saved row says a planner's start asked for it, for this
// ref, with the text it has now (#625). Every other case counts for
// nothing: no row, a row of another start's role, ref or text, another
// app's issue, an issue a person opened with the same text, a label a
// person or another app added, and Mergepace's own account not known. A
// row that can't be read lists Mergepace's own issue as unread, held for a
// person (#1093), and still counts for nothing on any other issue.
func TestPlannerTaskCounts(t *testing.T) {
	t.Parallel()
	const body = "Paths: a/x.go"
	builderRow := written("#70", body)
	for k, p := range builderRow.rows {
		p.Role = "builder"
		builderRow.rows[k] = p
	}
	noStart := written("#70", body)
	for k, p := range noStart.rows {
		p.Start = ""
		noStart.rows[k] = p
	}
	for _, c := range []struct {
		name, author, adder string
		st                  PlannerTaskStore
		self                string
		want, unread        bool
	}{
		{"as written", selfBot, selfBot, written("#70", body), selfBot, true, false},
		{"no row", selfBot, selfBot, &plannerFake{}, selfBot, false, false},
		{"no store", selfBot, selfBot, nil, selfBot, false, false},
		{"store can't be read", selfBot, selfBot, &plannerFake{err: errors.New("down")}, selfBot, true, true},
		{"store can't be read, another app's issue", "other-app[bot]", selfBot, &plannerFake{err: errors.New("down")}, selfBot, false, false},
		{"store can't be read, a reader's label", selfBot, "rae", &plannerFake{err: errors.New("down")}, selfBot, false, false},
		{"store can't be read, own account not known", selfBot, selfBot, &plannerFake{err: errors.New("down")}, "", false, false},
		{"another start's role", selfBot, selfBot, builderRow, selfBot, false, false},
		{"no start saved", selfBot, selfBot, noStart, selfBot, false, false},
		{"another ref's row", selfBot, selfBot, written("#71", body), selfBot, false, false},
		{"edited since", selfBot, selfBot, written("#70", "Paths: b/x.go"), selfBot, false, false},
		{"another app's issue", "other-app[bot]", "other-app[bot]", written("#70", body), selfBot, false, false},
		{"another app's label", selfBot, "other-app[bot]", written("#70", body), selfBot, false, false},
		{"a person's issue that looks like one", "otto", selfBot, written("#70", body), selfBot, false, false},
		{"a reader's label", selfBot, "rae", written("#70", body), selfBot, false, false},
		{"own account not known", selfBot, selfBot, written("#70", body), "", false, false},
		{"own account not an app's", "otto", "otto", written("#70", body), "otto", false, false},
	} {
		g, _ := plannerIssues(c.author, c.adder, body, c.st)
		self := c.self
		g.Self = func(context.Context) string { return self }
		tasks, err := g.Tasks(context.Background(), "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := len(tasks) == 1; got != c.want {
			t.Errorf("%s: task = %v, want %v", c.name, got, c.want)
			continue
		}
		if c.want && (!tasks[0].plannerOnly || tasks[0].plannerUnread != c.unread || tasks[0].Priority == UrgentPriority) {
			t.Errorf("%s: %+v, want planner-only (unread %v) and not urgent", c.name, tasks[0], c.unread)
		}
	}
}

// An edit by anyone else puts it back under the rule for edited tasks: a
// writer's edit, saved as approved for the new text, makes it a task as a
// person's approval does, no longer planner-only.
func TestPlannerTaskWriterEditIsOrdinary(t *testing.T) {
	t.Parallel()
	const body = "Paths: a/x.go\nmore"
	g, _ := plannerIssues(selfBot, selfBot, body, written("#70", "Paths: a/x.go"))
	g.Approvals = &textsFake{rows: map[string]TaskText{"#70": {Approved: TextKey(body), ApprovedBy: "wren"}}}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].plannerOnly {
		t.Fatalf("tasks = %+v, want #70 as a person's approved task", tasks)
	}
}

// A task that counts only as one Mergepace wrote for a planner waits for a
// person when its Paths line is missing, can't be read, or could reach the
// agent rules, .mergepace.yml or CI, whatever the ideas setting says; one
// with plain code is handed out. A person's task reaching CI is handed out
// with ideas at ask, as before: no other rule changes.
func TestPlannerTaskHeldForPerson(t *testing.T) {
	t.Parallel()
	for _, ideas := range []string{config.IdeasAsk, config.IdeasDecide} {
		for _, c := range []struct {
			name, body string
			held       bool
		}{
			{"plain code", "Paths: internal/x/x.go", false},
			{"no Paths line", "no paths here", true},
			{"a Paths line that can't be read", "Paths: internal/x/x.go, ../etc", true},
			{"CI", "Paths: .github/workflows/ci.yml", true},
			{"agent rules", "Paths: AGENTS.md", true},
			{"Mergepace's settings", "Paths: .mergepace.yml", true},
		} {
			src := newAppLabelFake(selfBot)
			src.issues[0].User.Login = selfBot
			src.issues[0].Body = c.body
			r := newRouter(t, src.fake)
			r.Src = src
			r.Config.Ideas = ideas
			r.TaskTexts = &textsFake{rows: map[string]TaskText{}}
			r.PlannerTasks = written("#70", c.body)
			r.SelfLogin = func(context.Context) string { return selfBot }
			res := next(t, r, "builder-1")
			if got := res.Task == nil || res.Status != Assigned; got != c.held {
				t.Errorf("ideas %s, %s: next = %+v, held %v, want %v", ideas, c.name, res, got, c.held)
				continue
			}
			if !c.held {
				continue
			}
			cl, err := r.Claim(context.Background(), "acme/app", "builder-2", "#70", []string{"internal/x/x.go"})
			if err != nil || cl.Status == Assigned {
				t.Errorf("ideas %s, %s: claim = %+v, %v, want refused", ideas, c.name, cl, err)
			}
		}
	}
	// A person's task reaching CI, with ideas at ask: handed out as before.
	f := &fake{issues: []github.Issue{{Number: 40, Title: "Tidy CI", Body: "Paths: .github/**", CreatedAt: now.Add(-time.Minute)}},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)}}
	r := newRouter(t, f)
	r.Config.Ideas = config.IdeasAsk
	r.PlannerTasks = &plannerFake{}
	r.SelfLogin = func(context.Context) string { return selfBot }
	if res := next(t, r, "builder-1"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("a person's task: %+v, want #40", res)
	}
}

// A person's allow, for the Paths line it was given for, releases a held
// planner task with ideas at ask, as it does at decide.
func TestPlannerTaskAllowReleases(t *testing.T) {
	t.Parallel()
	const body = "Paths: .github/workflows/ci.yml"
	src := newAppLabelFake(selfBot)
	src.issues[0].User.Login = selfBot
	src.issues[0].Body = body
	r := newRouter(t, src.fake)
	r.Src = src
	r.Config.Ideas = config.IdeasAsk
	r.TaskTexts = &textsFake{rows: map[string]TaskText{}}
	r.PlannerTasks = written("#70", body)
	r.SelfLogin = func(context.Context) string { return selfBot }
	r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#70": PathsKey([]string{".github/workflows/ci.yml"})}, nil
	}
	if res := next(t, r, "builder-1"); res.Task == nil || res.Task.Ref != "#70" {
		t.Fatalf("allowed: %+v, want #70", res)
	}
}

// placeFake is a PlannerTaskPlace: found is what Find answers; written
// counts writes.
type placeFake struct {
	st      *plannerFake
	found   string
	writes  int
	nextRef string
}

func (p *placeFake) Find(context.Context, string, string) (string, error) {
	p.st.mu.Lock()
	p.st.calls = append(p.st.calls, "find")
	p.st.mu.Unlock()
	return p.found, nil
}

func (p *placeFake) Write(context.Context, string, string, string) (string, error) {
	p.st.mu.Lock()
	p.st.calls = append(p.st.calls, "write")
	p.st.mu.Unlock()
	p.writes++
	return p.nextRef, nil
}

// The row is saved before the task is written, and its ref after; a retry
// finds the row and writes nothing again, one whose ref wasn't saved looks
// on the platform first, the same title with other text is refused naming
// the task that exists, and a refused save writes nothing.
func TestWritePlannerTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := now
	st := &plannerFake{}
	place := &placeFake{st: st, nextRef: "#80"}
	ref, err := WritePlannerTask(ctx, st, place, "acme/app", "s-a1", "Add x", "Paths: a/x.go", at)
	if err != nil || ref != "#80" {
		t.Fatalf("write: %q %v", ref, err)
	}
	if got := strings.Join(st.calls, ", "); got != "save, find, write, ref #80" {
		t.Fatalf("calls: %s", got)
	}
	// A retry: the row has its ref, nothing is written again.
	if ref, err := WritePlannerTask(ctx, st, place, "acme/app", "s-a1", "Add x", "Paths: a/x.go", at); err != nil || ref != "#80" || place.writes != 1 {
		t.Fatalf("retry: %q %v, %d writes", ref, err, place.writes)
	}
	// The same title with other text: refused, naming #80.
	if _, err := WritePlannerTask(ctx, st, place, "acme/app", "s-a1", "Add x", "Paths: b/x.go", at); err == nil || !strings.Contains(err.Error(), "#80") || place.writes != 1 {
		t.Fatalf("other text: %v, %d writes", err, place.writes)
	}
	// A write whose ref wasn't saved: found on the platform, not written again.
	st2 := &plannerFake{refErr: errors.New("down")}
	place2 := &placeFake{st: st2, nextRef: "#81"}
	if _, err := WritePlannerTask(ctx, st2, place2, "acme/app", "s-a1", "Add y", "Paths: a/y.go", at); err == nil || !strings.Contains(err.Error(), "isn't handed out yet") {
		t.Fatalf("ref not saved: %v", err)
	}
	st2.refErr = nil
	place2.found = "#81"
	if ref, err := WritePlannerTask(ctx, st2, place2, "acme/app", "s-a1", "Add y", "Paths: a/y.go", at); err != nil || ref != "#81" || place2.writes != 1 {
		t.Fatalf("found on retry: %q %v, %d writes", ref, err, place2.writes)
	}
	// Refused saves write nothing.
	for _, e := range []error{ErrNotPlannerStart, ErrPlannerTaskLimit, errors.New("down")} {
		st3 := &plannerFake{saveErr: e}
		place3 := &placeFake{st: st3, nextRef: "#82"}
		if _, err := WritePlannerTask(ctx, st3, place3, "acme/app", "s-b1", "Add z", "Paths: a/z.go", at); !errors.Is(err, e) || place3.writes != 0 {
			t.Fatalf("%v: got %v, %d writes", e, err, place3.writes)
		}
	}
	if _, err := WritePlannerTask(ctx, nil, place, "acme/app", "s-a1", "Add x", "Paths: a/x.go", at); err == nil {
		t.Fatal("no store: written")
	}
}

// When Mergepace edits a task that still counts, the new hash is saved
// first, so it keeps counting; when that can't be saved, nothing is
// edited. An edit of a task that no longer counts saves nothing.
func TestEditPlannerTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := written("#70", "old")
	edited := 0
	edit := func(context.Context) error {
		st.mu.Lock()
		st.calls = append(st.calls, "edit")
		st.mu.Unlock()
		edited++
		return nil
	}
	if err := EditPlannerTask(ctx, st, "acme/app", "#70", "old", "new", now, edit); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(st.calls, ", "); got != "rehash, edit" {
		t.Fatalf("calls: %s", got)
	}
	rows, _ := st.PlannerTasks(ctx, "acme/app", []string{"#70"})
	if rows["#70"].Key != TextKey("new") {
		t.Fatalf("new hash not saved: %+v", rows["#70"])
	}
	// No longer counting (the saved hash is "new"): edited, nothing saved.
	if err := EditPlannerTask(ctx, st, "acme/app", "#70", "other", "newer", now, edit); err != nil || edited != 2 {
		t.Fatalf("not counting: %v, %d edits", err, edited)
	}
	if rows, _ := st.PlannerTasks(ctx, "acme/app", []string{"#70"}); rows["#70"].Key != TextKey("new") {
		t.Fatalf("a task that no longer counts got a hash: %+v", rows["#70"])
	}
	st.err = errors.New("down")
	if err := EditPlannerTask(ctx, st, "acme/app", "#70", "new", "newest", now, edit); err == nil || edited != 2 {
		t.Fatalf("hash not saved: %v, %d edits", err, edited)
	}
}

// A task Mergepace wrote for a planner whose saved record can't be read is
// held for a person, whatever its Paths line and the ideas setting say:
// next_task and claim_task say why, and its pull request that changes CI
// needs a person at merge, with the reason in the log, rather than reading
// as no task (#1093). A person's allow for its Paths line releases it.
func TestPlannerTaskRowUnreadHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rules := []string{"internal/x/x.go", ".github/workflows/ci.yml"}
	for _, ideas := range []string{config.IdeasAsk, config.IdeasDecide} {
		r, _ := plannerRouter(t, ideas)
		r.PlannerTasks = &plannerFake{err: errors.New("database down")}
		var log bytes.Buffer
		r.Log = slog.New(slog.NewTextHandler(&log, nil))
		cfg, err := r.cfg("acme/app")
		if err != nil {
			t.Fatal(err)
		}

		res := next(t, r, "builder-1")
		if res.Status == Assigned || !slices.ContainsFunc(res.Skipped, func(s Skip) bool { return s.Task == "#70" && s.With == plannerUnreadWith }) {
			t.Errorf("ideas %s: next = %+v, want #70 held, saying its record can't be read", ideas, res)
		}
		cl, err := r.Claim(ctx, "acme/app", "builder-2", "#70", []string{"internal/x/x.go"})
		if err != nil || cl.Status == Assigned || !strings.Contains(cl.Reason, "couldn't read its record") {
			t.Errorf("ideas %s: claim = %+v, %v, want refused, saying why", ideas, cl, err)
		}

		h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false)
		if !h.Needs || h.NoTask || !slices.Equal(h.Files, []string{".github/workflows/ci.yml"}) {
			t.Errorf("ideas %s: merge = %+v, want a person for the CI file", ideas, h)
		}
		if !strings.Contains(log.String(), "planner record can't be read") {
			t.Errorf("ideas %s: the hold's reason isn't logged: %s", ideas, log.String())
		}

		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#70": PathsKey([]string{"internal/x/x.go"})}, nil
		}
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false); h.Needs {
			t.Errorf("ideas %s, allowed: %+v, want none", ideas, h)
		}
		if res := next(t, r, "builder-3"); res.Task == nil || res.Task.Ref != "#70" {
			t.Errorf("ideas %s, allowed: next = %+v, want #70", ideas, res)
		}
	}
}
