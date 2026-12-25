package route

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// asking puts the question label on issue n of f.
func asking(f *fake, n int, label string) {
	for i := range f.issues {
		if f.issues[i].Number == n {
			f.issues[i].Labels = append(f.issues[i].Labels, github.Label{Name: label})
		}
	}
}

// next_task never hands out an issue with the question label, whatever its
// other labels, and hands it out again once the label is removed.
func TestNextSkipsQuestionLabel(t *testing.T) {
	f := baseFake()
	asking(f, 11, "needs-answer")
	r := newRouter(t, f)
	ctx := context.Background()
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "#12" {
		t.Fatalf("got %s %+v, want #12 (#10 clashes, #11 has a question)", res.Status, res.Task)
	}
	for _, s := range res.Skipped {
		if s.Task == "#11" {
			t.Fatalf("#11 listed as skipped: %+v", s)
		}
	}
	if refs, _, _ := r.CachedReadyTasks("acme/app"); strings.Contains(strings.Join(refs, " "), "#11") {
		t.Fatalf("ready tasks %v list #11", refs)
	}
	// Case doesn't matter.
	f = baseFake()
	asking(f, 11, "Needs-Answer")
	asking(f, 12, "NEEDS-ANSWER")
	r = newRouter(t, f)
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status == Assigned {
		t.Fatalf("got %+v, want nothing handed out", res.Task)
	}
	// The label removed: handed out again.
	f.issues[1].Labels = nil
	r.Invalidate("acme/app")
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Task.Ref != "#11" {
		t.Fatalf("got %s %+v, want #11 once the label is removed", res.Status, res.Task)
	}
}

// The repository's own question label is the one that counts.
func TestNextReadsQuestionLabelFromSettings(t *testing.T) {
	f := baseFake()
	asking(f, 11, "needs-answer")
	asking(f, 12, "on-hold")
	r := newRouter(t, f)
	r.ConfigFor = func(string) (config.Config, error) {
		c := r.Config
		c.Tasks.QuestionLabel = "on-hold"
		return c, nil
	}
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "#11" {
		t.Fatalf("got %s %+v, want #11 (needs-answer isn't this repository's question label)", res.Status, res.Task)
	}
}

// claim_task refuses a new claim on an issue with the question label (even
// one without the task label), but renews a claim the agent already holds.
func TestClaimRefusesQuestionLabel(t *testing.T) {
	f := baseFake()
	f.issues = append(f.issues, github.Issue{Number: 20, Title: "Asked", Labels: []github.Label{{Name: "needs-answer"}}})
	r := newRouter(t, f)
	ctx := context.Background()
	res, err := r.Claim(ctx, "acme/app", "builder-1", "#20", []string{"docs/x.md"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Lease != nil || !strings.Contains(res.Reason, `"needs-answer" label`) {
		t.Fatalf("got %+v, want a wait naming the question label", res)
	}
	if len(r.Leases.Active("acme/app", now)) != 0 {
		t.Fatal("a claim was granted")
	}
	// Other tasks are claimed as usual, from the same cached read.
	res, err = r.Claim(ctx, "acme/app", "builder-1", "#11", []string{"web/src/settings/**"})
	if err != nil || res.Status != Assigned {
		t.Fatalf("#11: %+v, %v", res, err)
	}
	if f.questionReads != 1 {
		t.Fatalf("question label read %d times, want 1 (cached)", f.questionReads)
	}
	// A builder that holds #11 then adds the label still renews its claim
	// (it releases it when it stops).
	asking(f, 11, "needs-answer")
	r.Invalidate("acme/app")
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "#11", []string{"web/src/settings/**"}); res.Status != Assigned {
		t.Fatalf("renewal: %+v, want assigned", res)
	}
	// Another agent can't claim it.
	if res, _ := r.Claim(ctx, "acme/app", "builder-2", "#11", []string{"web/src/settings/**"}); res.Status != Wait {
		t.Fatalf("builder-2: %+v, want wait", res)
	}
	// The fix-main task has no labels: never read.
	reads := f.questionReads
	_, _ = r.Claim(ctx, "acme/app", "builder-3", FixMainRef, []string{"x"})
	if f.questionReads != reads {
		t.Fatal("the question label was read for the fix-main task")
	}
}

// When the question label's issues can't be read, the last list read
// answers: a task last seen with the label stays refused. A failed read is
// used until the cache time ends. When no list was ever read, a new claim
// waits (fail closed), and so do the next ones within the cache time
// without reading again; a held claim still renews.
func TestClaimQuestionReadFails(t *testing.T) {
	f := baseFake()
	asking(f, 11, "needs-answer")
	r := newRouter(t, f)
	clock := now
	r.Now = func() time.Time { return clock }
	ctx := context.Background()
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "#11", []string{"web/src/settings/**"}); res.Status != Wait {
		t.Fatalf("got %+v, want wait", res)
	}
	f.questionErr = errors.New("boom")
	r.Invalidate("acme/app") // a webhook: the list is read again
	if res, _ := r.Claim(ctx, "acme/app", "builder-2", "#11", []string{"web/src/settings/**"}); res.Status != Wait {
		t.Fatalf("read failed: got %+v, want wait from the last list", res)
	}
	reads := f.questionReads
	if res, err := r.Claim(ctx, "acme/app", "builder-2", "#12", []string{"docs/**"}); err != nil || res.Status != Assigned {
		t.Fatalf("#12: %+v, %v", res, err)
	}
	if f.questionReads != reads {
		t.Fatal("a failed read was tried again within the cache time")
	}

	// Never read: a new claim waits, and isn't answered from a cached
	// empty list. The failure is remembered: two claims in a row make one
	// read.
	f = baseFake()
	f.questionErr = errors.New("no access to issues")
	r = newRouter(t, f)
	clock = now
	r.Now = func() time.Time { return clock }
	for i, task := range []string{"#11", "#12"} {
		res, err := r.Claim(ctx, "acme/app", "builder-1", task, []string{"docs/" + task})
		if err != nil || res.Status != Wait || !strings.Contains(res.Reason, "Couldn't read") {
			t.Fatalf("no list ever read, claim %d: %+v, %v; want wait", i+1, res, err)
		}
	}
	if f.questionReads != 1 {
		t.Fatalf("question label read %d times, want 1 (a failed first read is remembered)", f.questionReads)
	}
	// Still failing after the cache time: read again, still a wait.
	clock = clock.Add(r.taskTTL())
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "#12", []string{"docs/**"}); res.Status != Wait {
		t.Fatalf("after the cache time: %+v, want wait", res)
	}
	if f.questionReads != 2 {
		t.Fatalf("question label read %d times after the cache time, want 2", f.questionReads)
	}
	// A claim next_task gave is still renewed.
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != "#11" {
		t.Fatalf("next: %+v, %v", res, err)
	}
	if res, err := r.Claim(ctx, "acme/app", "builder-1", "#11", []string{"web/src/settings/**"}); err != nil || res.Status != Assigned {
		t.Fatalf("held claim: %+v, %v; want renewed", res, err)
	}
	// Once the list can be read, claims go on: after the cache time, or
	// at once after a webhook.
	f.questionErr = nil
	r.Invalidate("acme/app")
	if res, err := r.Claim(ctx, "acme/app", "builder-2", "#12", []string{"docs/**"}); err != nil || res.Status != Assigned {
		t.Fatalf("list read: %+v, %v", res, err)
	}
}

// Only issues that carry the label count, whatever the list read returned.
func TestLabelledChecksTheLabels(t *testing.T) {
	f := baseFake()
	f.labelled = map[string][]int{"needs-answer": {10, 11}} // the read returns #10 and #11
	asking(f, 11, "Needs-Answer")
	refs, err := GitHubIssues{Src: f}.Labelled(context.Background(), "acme/app", "needs-answer")
	if err != nil || len(refs) != 1 || refs[0] != "#11" {
		t.Fatalf("refs %v, err %v, want [#11]", refs, err)
	}
}

// withoutQuestions drops the tasks carrying the label (spaces at its ends
// ignored) and leaves the list it was given as it was.
func TestWithoutQuestions(t *testing.T) {
	tasks := []Task{{Ref: "a", labels: []string{"x", " needs-answer "}}, {Ref: "b", labels: []string{"x"}}, {Ref: "c"}}
	got := withoutQuestions(tasks, "needs-answer")
	if len(got) != 2 || got[0].Ref != "b" || got[1].Ref != "c" || tasks[0].Ref != "a" {
		t.Fatalf("got %+v", got)
	}
	if got := withoutQuestions(tasks, ""); len(got) != 3 {
		t.Fatalf("no label: %+v", got)
	}
}

// The question label goes on after the list was cached, and no webhook
// arrives: the single-task read right before handing it out sees it, so the
// task isn't handed out and the next one is.
func TestNextCheckSkipsTaskAskedSinceCached(t *testing.T) {
	f := baseFake()
	r, c := checkingRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app") // #10, #11, #12 cached
	asking(f, 11, "Needs-Answer")
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("got %+v, %v; want #12 (#11 has a question, #10 clashes)", res, err)
	}
	if got := c.checked(); len(got) != 2 || got[0] != 11 || got[1] != 12 {
		t.Fatalf("checked %v, want [11 12]", got)
	}
}

// labelSource is a task source that lists its tasks by label.
type labelSource struct {
	listSource
	asked []string
	err   error
	reads *int
}

func (s labelSource) Labelled(context.Context, string, string) ([]string, error) {
	*s.reads++
	return s.asked, s.err
}

// Asked reads every source that lists by label into one list, shared by
// claims and the dispatcher: a task of either source is asked, from one
// read each within the cache time. A source that can't list by label adds
// nothing, and its tasks are never asked.
func TestAskedReadsEverySource(t *testing.T) {
	var ghReads, linReads int
	owns := func(prefix string) func(string) bool {
		return func(ref string) bool { return strings.HasPrefix(ref, prefix) }
	}
	gh := labelSource{listSource: listSource{name: "github", owns: owns("#")}, asked: []string{"#11"}, reads: &ghReads}
	lin := labelSource{listSource: listSource{name: "linear", owns: owns("LIN-")}, asked: []string{"LIN-2"}, reads: &linReads}
	plain := listSource{name: "builtin", owns: owns("mp-")}
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{gh, lin, plain}
	ctx := context.Background()

	refs, unread, label := r.Asked(ctx, "acme/app")
	if unread || label != "needs-answer" || len(refs) != 2 || !refs["#11"] || !refs["LIN-2"] {
		t.Fatalf("Asked = %v, %v, %q; want #11 and LIN-2 under needs-answer", refs, unread, label)
	}
	for _, task := range []string{"#11", "LIN-2"} {
		if asked, unread, _ := r.asksQuestion(ctx, "acme/app", task); !asked || unread {
			t.Fatalf("%s: asked %v, unread %v; want asked", task, asked, unread)
		}
	}
	if asked, _, _ := r.asksQuestion(ctx, "acme/app", "#12"); asked {
		t.Fatal("#12 asked")
	}
	if ghReads != 1 || linReads != 1 {
		t.Fatalf("reads: github %d, linear %d; want one each (shared)", ghReads, linReads)
	}

	// One source fails after a webhook: the last whole list answers.
	r.TaskSources[1] = labelSource{listSource: lin.listSource, err: errors.New("boom"), reads: &linReads}
	r.Invalidate("acme/app")
	if refs, unread, _ := r.Asked(ctx, "acme/app"); unread || !refs["#11"] || !refs["LIN-2"] {
		t.Fatalf("after a failed read: %v, %v; want the last list", refs, unread)
	}

	// The fallback is per source (#1173): github's fresh list counts (#11
	// answered, #13 asked) while linear's last list answers for it.
	r.TaskSources[0] = labelSource{listSource: gh.listSource, asked: []string{"#13"}, reads: &ghReads}
	r.Invalidate("acme/app")
	if refs, unread, _ := r.Asked(ctx, "acme/app"); unread || len(refs) != 2 || !refs["#13"] || !refs["LIN-2"] {
		t.Fatalf("one source failing: %v, %v; want #13 fresh and LIN-2 from linear's last list", refs, unread)
	}
	// A new source that never answered: its tasks can't be told (fail
	// closed), the others' lists still count.
	var newReads int
	r.TaskSources = append(r.TaskSources, labelSource{listSource: listSource{name: "jira", owns: owns("JRA-")}, err: errors.New("boom"), reads: &newReads})
	r.Invalidate("acme/app")
	if refs, unread, _ := r.Asked(ctx, "acme/app"); !unread || !refs["#13"] || !refs["LIN-2"] {
		t.Fatalf("a source never read: %v, %v; want unread, with the others' lists", refs, unread)
	}

	// A source that can't list by label: its tasks are never asked, and
	// never wait for an unread list either.
	r = newRouter(t, baseFake())
	r.TaskSources = []TaskSource{labelSource{listSource: gh.listSource, err: errors.New("boom"), reads: &ghReads}, plain}
	if asked, unread, _ := r.asksQuestion(ctx, "acme/app", "mp-aaaaaa"); asked || unread {
		t.Fatalf("mp-aaaaaa: asked %v, unread %v; want neither", asked, unread)
	}
	if _, unread, _ := r.asksQuestion(ctx, "acme/app", "#11"); !unread {
		t.Fatal("#11 with no list ever read: want unread (fail closed)")
	}

	// No question label: nothing is read.
	r.Config.Tasks.QuestionLabel = ""
	reads := ghReads
	if refs, unread, label := r.Asked(ctx, "acme/app"); refs != nil || unread || label != "" || ghReads != reads {
		t.Fatalf("no label: %v, %v, %q, %d reads", refs, unread, label, ghReads-reads)
	}
}

// A source that can't list by label warns through Router.Log (the
// server's logger), not the process default.
func TestAskedWarnsThroughRouterLog(t *testing.T) {
	var reads int
	var out bytes.Buffer
	gh := labelSource{listSource: listSource{name: "github", owns: func(ref string) bool { return strings.HasPrefix(ref, "#") }},
		err: errors.New("boom"), reads: &reads}
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{gh}
	r.Log = slog.New(slog.NewTextHandler(&out, nil))
	if _, unread, _ := r.Asked(context.Background(), "acme/app"); !unread {
		t.Fatal("a source that failed on its first read: want unread")
	}
	if got := out.String(); !strings.Contains(got, "question label: couldn't read which tasks carry it") || !strings.Contains(got, "boom") {
		t.Fatalf("Router.Log got %q", got)
	}
}

// TaskAsked answers as claim_task reads the question label, for Mergepace's
// own merge (#2152): the task with the label is asked, another isn't, the
// label removed (after a webhook) frees it, and a list never read is
// unread (the caller holds).
func TestTaskAsked(t *testing.T) {
	t.Parallel()
	f := baseFake()
	asking(f, 11, "needs-answer")
	r := newRouter(t, f)
	ctx := context.Background()
	if asked, unread, label := r.TaskAsked(ctx, "acme/app", "#11"); !asked || unread || label != "needs-answer" {
		t.Fatalf("#11: asked %v, unread %v, label %q; want asked under needs-answer", asked, unread, label)
	}
	if asked, unread, _ := r.TaskAsked(ctx, "acme/app", "#12"); asked || unread {
		t.Fatalf("#12: asked %v, unread %v; want neither", asked, unread)
	}
	for i := range f.issues {
		if f.issues[i].Number == 11 {
			f.issues[i].Labels = nil
		}
	}
	r.Invalidate("acme/app")
	if asked, unread, _ := r.TaskAsked(ctx, "acme/app", "#11"); asked || unread {
		t.Fatalf("label removed: asked %v, unread %v; want neither", asked, unread)
	}

	f = baseFake()
	f.questionErr = errors.New("no access to issues")
	r = newRouter(t, f)
	if _, unread, _ := r.TaskAsked(ctx, "acme/app", "#12"); !unread {
		t.Fatal("no list ever read: want unread (fail closed)")
	}
}

// A "Needs a person:" escalation after a "Question:" is the newest open
// question, not its answer; a later answer or merge still settles it, and
// one from an account without write access counts neither way.
func TestOpenQuestionNeedsAPerson(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	mayWrite := func(l string) (bool, error) { return l != "outsider", nil }
	q := askComment{Login: "a", At: at(0), Body: "Question: where from?"}
	np := askComment{Login: "b", At: at(1), Body: "Needs a person: how should it get the facts?"}
	for _, tc := range []struct {
		name    string
		cs      []askComment
		merged  []time.Time
		found   bool
		settled bool
		line    string
	}{
		{"escalation is open", []askComment{q, np}, nil, true, false, "Needs a person: how should it get the facts?"},
		{"answer settles", []askComment{q, np, {Login: "c", At: at(2), Body: "Answer: from git"}}, nil, true, true, "Needs a person: how should it get the facts?"},
		{"planner answer settles", []askComment{q, np, {Login: "c", At: at(2), Body: "Answer (planner): from git"}}, nil, true, true, "Needs a person: how should it get the facts?"},
		{"merge settles", []askComment{q, np}, []time.Time{at(3)}, true, true, "Needs a person: how should it get the facts?"},
		{"outsider escalation ignored", []askComment{q, {Login: "outsider", At: at(1), Body: "Needs a person: x"}}, nil, true, false, "Question: where from?"},
		{"outsider alone not found", []askComment{{Login: "outsider", At: at(1), Body: "Needs a person: x"}}, nil, false, false, ""},
	} {
		got, found, err := openQuestion(tc.cs, tc.merged, mayWrite)
		if err != nil || found != tc.found || got.Settled != tc.settled || got.Line != tc.line {
			t.Errorf("%s: got %+v found=%v err=%v", tc.name, got, found, err)
		}
	}
}

// A status line from the account that asked doesn't answer (#5278); an
// "Answer…" from it, another account's comment or a merge still does.
func TestOpenQuestionStatusLinesDontAnswer(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	mayWrite := func(string) (bool, error) { return true, nil }
	q := askComment{Login: "lead", At: at(0), Body: "Owner? PR 5248 can be merged. Options: (1) merge (2) close"}
	for _, tc := range []struct {
		name    string
		cs      []askComment
		merged  []time.Time
		settled bool
	}{
		{"planner status only", []askComment{q, {Login: "lead", At: at(60), Body: "Planner run: done. Nothing to file."}, {Login: "lead", At: at(120), Body: "Builder run: done"}, {Login: "lead", At: at(130), Body: "Giving this task back: x"}}, nil, false},
		{"status from another account", []askComment{q, {Login: "bot", At: at(60), Body: "Planner run: done"}}, nil, false},
		{"other note from the asker", []askComment{q, {Login: "lead", At: at(60), Body: "Bumping this."}}, nil, false},
		{"answer from the asker", []askComment{q, {Login: "lead", At: at(60), Body: "Answer: merge it"}}, nil, true},
		{"answer with a name", []askComment{q, {Login: "lead", At: at(60), Body: "Answer (planner): close"}}, nil, true},
		{"other account replies", []askComment{q, {Login: "lead", At: at(60), Body: "Planner run: done"}, {Login: "owner", At: at(70), Body: "merge it"}}, nil, true},
		{"merge settles", []askComment{q, {Login: "lead", At: at(60), Body: "Planner run: done"}}, []time.Time{at(90)}, true},
	} {
		got, found, err := openQuestion(tc.cs, tc.merged, mayWrite)
		if err != nil || !found || got.Settled != tc.settled {
			t.Errorf("%s: got %+v found=%v err=%v, want settled=%v", tc.name, got, found, err, tc.settled)
		}
	}
}

func TestParseOptions(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 201)
	for _, tc := range []struct {
		name string
		line string
		want []string
		rec  int
	}{
		{"two with recommendation", "Needs a person: which way? Options: (1) keep it (2) drop it Recommended: (2)", []string{"keep it", "drop it"}, 2},
		{"five", "Question: which? Options: (1) a (2) b (3) c (4) d (5) e Recommended: (5)", []string{"a", "b", "c", "d", "e"}, 5},
		{"no recommendation", "Owner? Options: (1) yes (2) no", []string{"yes", "no"}, 0},
		{"plain bold ok", "> Needs a person: which? Options: (1) a (2) b Recommended: (1).", []string{"a", "b"}, 1},
		{"number inside text", "Question: q? Options: (1) see (3) below (2) b", []string{"see (3) below", "b"}, 0},
		{"one option", "Needs a person: q? Options: (1) only Recommended: (1)", nil, 0},
		{"six options", "Needs a person: q? Options: (1) a (2) b (3) c (4) d (5) e (6) f", nil, 0},
		{"option too long", "Needs a person: q? Options: (1) " + long + " (2) b", nil, 0},
		{"200 characters ok", "Needs a person: q? Options: (1) " + long[:200] + " (2) b", []string{long[:200], "b"}, 0},
		{"unknown recommended", "Needs a person: q? Options: (1) a (2) b Recommended: (3)", nil, 0},
		{"recommended not a number", "Needs a person: q? Options: (1) a (2) b Recommended: (b)", nil, 0},
		{"no options", "Needs a person: which way?", nil, 0},
		{"out of order", "Needs a person: q? Options: (2) a (1) b", nil, 0},
		{"not a question line", "Options: (1) a (2) b", nil, 0},
		{"later marker twice", "Question: q? Options: (1) like (2) above (2) b", nil, 0},
		{"third marker twice", "Question: q? Options: (1) a (2) b (3) c, see (3)", nil, 0},
		{"tail recommendation dropped", "Needs a person: q? Options: (1) keep it (my recommendation) (2) drop it (Recommended). Recommended: (1)", []string{"keep it", "drop it"}, 1},
		{"other brackets stay", "Needs a person: q? Options: (1) keep it (for now) (2) drop it", []string{"keep it (for now)", "drop it"}, 0},
		{"only a tail is empty", "Needs a person: q? Options: (1) (my recommendation) (2) b", nil, 0},
		{"two Options", "Question: q? Options: (1) a (2) b Options: (1) c (2) d", nil, 0},
	} {
		got, rec := ParseOptions(tc.line)
		if !slices.Equal(got, tc.want) || rec != tc.rec {
			t.Errorf("%s: got %q %d, want %q %d", tc.name, got, rec, tc.want, tc.rec)
		}
	}
}

// A question line cut for showing keeps its whole line for its options; one
// past MaxFullLine keeps none.
func TestOpenQuestionFullLine(t *testing.T) {
	t.Parallel()
	mayWrite := func(string) (bool, error) { return true, nil }
	body := "Needs a person: " + strings.Repeat("why ", 40) + "Options: (1) first way (2) second way Recommended: (2)"
	q, found, err := openQuestion([]askComment{{Login: "a", At: time.Unix(1, 0), Body: body}}, nil, mayWrite)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if utf8.RuneCountInString(q.Line) > MaxQuestionLine {
		t.Errorf("line not cut: %d", utf8.RuneCountInString(q.Line))
	}
	opts, rec := ParseOptions(q.FullLine)
	if !slices.Equal(opts, []string{"first way", "second way"}) || rec != 2 {
		t.Errorf("got %q %d", opts, rec)
	}
	q, _, _ = openQuestion([]askComment{{Login: "a", At: time.Unix(1, 0), Body: "Question: " + strings.Repeat("x", MaxFullLine)}}, nil, mayWrite)
	if q.FullLine != "" {
		t.Errorf("long line kept: %d", len(q.FullLine))
	}
}

// Asked keys each source by its kind and name, not its place (#344): turning
// one source off keeps the other's last list when it fails, and two sources
// that share a key get no fallback.
func TestAskedKeepsAnswersWhenASourceIsRemoved(t *testing.T) {
	t.Parallel()
	var ghReads, linReads int
	owns := func(prefix string) func(string) bool {
		return func(ref string) bool { return strings.HasPrefix(ref, prefix) }
	}
	gh := labelSource{listSource: listSource{name: "github", owns: owns("#")}, asked: []string{"#11"}, reads: &ghReads}
	lin := labelSource{listSource: listSource{name: "linear", owns: owns("LIN-")}, asked: []string{"LIN-2"}, reads: &linReads}
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{gh, lin}
	ctx := context.Background()
	if refs, unread, _ := r.Asked(ctx, "acme/app"); unread || !refs["#11"] || !refs["LIN-2"] {
		t.Fatalf("first read: %v, %v", refs, unread)
	}
	// The first source is turned off: linear moves to place 0 and then
	// fails; its last list must still answer.
	r.TaskSources = []TaskSource{labelSource{listSource: lin.listSource, err: errors.New("boom"), reads: &linReads}}
	r.Invalidate("acme/app")
	if refs, unread, _ := r.Asked(ctx, "acme/app"); unread || !refs["LIN-2"] {
		t.Fatalf("after removing github: %v, %v; want linear's last list", refs, unread)
	}

	// Two sources with one key: no fallback, fail closed.
	r = newRouter(t, baseFake())
	r.TaskSources = []TaskSource{gh, gh}
	if _, unread, _ := r.Asked(ctx, "acme/app"); unread {
		t.Fatal("first read of twins: want a list")
	}
	r.TaskSources = []TaskSource{gh, labelSource{listSource: gh.listSource, err: errors.New("boom"), reads: &ghReads}}
	r.Invalidate("acme/app")
	if _, unread, _ := r.Asked(ctx, "acme/app"); !unread {
		t.Fatal("twins sharing a key, one failing: want unread, no fallback")
	}
}

// QuestionText is the question alone: without what starts the line and,
// when they can be read as buttons, without its options.
func TestQuestionText(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"Needs a person: Where does it go? The design doesn't say. Options: (1) here (2) there Recommended: (1)": "Where does it go? The design doesn't say.",
		"Question: Owner? Which way?":                     "Which way?",
		"**Owner? Which way?**":                           "Which way?",
		"Question: which one? Options: (1) a (2) b (2) c": "which one? Options: (1) a (2) b (2) c", // not readable as buttons: kept
		"Question: Options: (1) a (2) b":                  "",
		"Question:":                                       "",
		"Not a question":                                  "",
		"":                                                "",
	} {
		if got := QuestionText(line); got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}
