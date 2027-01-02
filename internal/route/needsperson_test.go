package route

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// "Could match" is decided on the safe side (#2649): a glob that might
// reach agent rules, .mergepace.yml or CI counts, and so does one that
// can't be read; a missing Paths line counts too.
func TestNeedsPerson(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		paths []string
		want  bool
	}{
		{nil, true}, // no Paths line
		{[]string{"**"}, true},
		{[]string{"*"}, true},
		{[]string{"*.yml"}, true}, // .mergepace.yml
		{[]string{".github/**"}, true},
		{[]string{".github/workflows/ci.yml"}, true},
		{[]string{".github"}, true},
		{[]string{"docs/**"}, true}, // docs/AGENTS.md could be there
		{[]string{"docs"}, true},
		{[]string{"**/AGENTS.md"}, true},
		{[]string{"internal/web/CLAUDE.md"}, true}, // nested
		{[]string{"internal/web/claude.md"}, true}, // any case
		{[]string{"**/*.md"}, true},
		{[]string{"internal/*/AGENTS.*"}, true},
		{[]string{".mergepace.yml"}, true},
		{[]string{"tools/.claude/settings.json"}, true},
		{[]string{".grok/rules.md"}, true},
		{[]string{"web/.grok/**"}, true},       // nested
		{[]string{".GROK/hooks/pre.sh"}, true}, // any case
		{[]string{"src/grok.go"}, false},
		{[]string{"grok/rules.md"}, false}, // not the hidden folder
		{[]string{"ci/Jenkinsfile"}, true},
		{[]string{"CLAUDE.local.md"}, true},
		{[]string{"sub/CLAUDE.local.md"}, true},
		{[]string{"sub/claude.local.md"}, true}, // any case
		{[]string{".mcp.json"}, true},
		{[]string{"tools/.mcp.json"}, true},
		{[]string{"src/mcp.go"}, false},
		{[]string{"src/mcp.json"}, false},                 // not the hidden file
		{[]string{"internal/route/route.go", "**"}, true}, // any one counts
		{[]string{"web/[/x.go"}, true},                    // can't be read: counts
		{[]string{"web/[a-z]*/x"}, true},                  // x could be a folder, as a plain "docs" is
		{[]string{"web/[a-z]*/x.go"}, false},
		{[]string{"web/src/"}, true}, // a folder
		{[]string{"internal/route/route.go"}, false},
		{[]string{"internal/route/*.go", "internal/route/*_test.go"}, false},
		{[]string{"docs/tasks.md", "docs/guide/whats-new/*-2649-*.md"}, false},
		{[]string{"internal/store/migrations/0083_*.sql"}, false},
		{[]string{"src/**/*.go"}, true}, // src/.claude/x.go
		{[]string{"src/*/*.go"}, true},  // the same
		{[]string{"src/x/*.go"}, false},
		{[]string{"github/*.go"}, false},
		{[]string{"README.md"}, false},
		{[]string{`docs\AGENTS.md`}, true}, // a "\" counts: read as a folder by some, an escape by path.Match
		{[]string{`.github\workflows\ci.yml`}, true},
		{[]string{`src\x.go`}, true},
		{[]string{"{.github,src}/workflows/ci.yml"}, true}, // braces count
		{[]string{"src/{a,b}.go"}, true},
		{[]string{"[!x]GENTS.md"}, true}, // "not x" to shells and code hosts, "! or x" to path.Match
		{[]string{"docs/[!a]*.md"}, true},
		{[]string{"src/[!.]*.go"}, true},
		{[]string{"[^x]GENTS.md"}, true},
		{[]string{"app/[id]/page.tsx"}, false},         // a class every tool reads alike
		{[]string{"./.github/workflows/ci.yml"}, true}, // a leading ./ is trimmed
		{[]string{"./internal/route/route.go"}, false},
		{[]string{"packages/web*"}, true}, // could be a folder: packages/website/AGENTS.md
		{[]string{"docs/sub*"}, true},     // docs/subsite/CLAUDE.md
		{[]string{"docs/sub?"}, true},
		{[]string{"docs/v[0-9]"}, true},
		{[]string{"src/web*/"}, true},
		{[]string{"src/web*.go"}, false}, // a dot after the last wildcard: a file
		{[]string{"src/a.*"}, true},      // could be src/a.claude/… too: no dot after the wildcard
	} {
		if got := NeedsPerson(c.paths); got != c.want {
			t.Errorf("NeedsPerson(%q) = %v, want %v", c.paths, got, c.want)
		}
	}
}

// Two wildcard parts that can't meet keep the task free; parts that might
// meet count.
func TestCouldMatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		p, f string
		want bool
	}{
		{"*.go", "*.md", false},
		{"*.md", "a*", true},
		{"x*", "a*", false},
		{"*s.md", "*.md", true},
		{"docs/*", "**/AGENTS.md", true},
		{"docs/*/x.go", "**/AGENTS.md", false},
		{"**/x.go", ".github/**", true}, // .github/x.go
		{".", "**/AGENTS.md", true},
		{"", ".mergepace.yml", true},
	} {
		if got := CouldMatch(c.p, c.f); got != c.want {
			t.Errorf("CouldMatch(%q, %q) = %v, want %v", c.p, c.f, got, c.want)
		}
	}
}

// ideasFake: #40 reaches CI, #41 has no Paths line, #42 is plain code.
func ideasFake() *fake {
	return &fake{
		issues: []github.Issue{
			{Number: 40, Title: "Tidy CI", Body: "Paths: .github/**", CreatedAt: now.Add(-3 * time.Minute)},
			{Number: 41, Title: "Something", Body: "no paths here", CreatedAt: now.Add(-2 * time.Minute)},
			{Number: 42, Title: "Code", Body: "Paths: internal/x/x.go", CreatedAt: now.Add(-time.Minute)},
		},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
}

func ideasRouter(t *testing.T, f *fake, ideas string) *Router {
	t.Helper()
	r := newRouter(t, f)
	r.Config.Ideas = ideas
	return r
}

// With ideas at ask nothing changes: a task reaching CI goes out as before.
func TestNeedsPersonAskChangesNothing(t *testing.T) {
	t.Parallel()
	for _, ideas := range []string{config.IdeasAsk, "", "maybe"} {
		r := ideasRouter(t, ideasFake(), ideas)
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			t.Fatal("allows read with ideas at ask")
			return nil, nil
		}
		res := next(t, r, "builder-1")
		if res.Task == nil || res.Task.Ref != "#40" {
			t.Fatalf("ideas %q: got %+v, want #40", ideas, res)
		}
		if c, err := r.Claim(context.Background(), "acme/app", "builder-2", "#41", []string{"x/**"}); err != nil || c.Status != Assigned {
			t.Fatalf("ideas %q: claim #41: %+v, %v", ideas, c, err)
		}
	}
}

// With ideas at decide, tasks with no Paths line or reaching CI are held
// with needs_person (one task_held each, per Paths line) and the free one
// goes out; once only held ones are left, the answer says a person must
// allow them on Today.
func TestNeedsPersonHeldOnDecide(t *testing.T) {
	t.Parallel()
	r := ideasRouter(t, ideasFake(), config.IdeasDecide)
	res := next(t, r, "builder-1")
	if res.Task == nil || res.Task.Ref != "#42" {
		t.Fatalf("got %+v, want #42", res)
	}
	held := map[string]Skip{}
	for _, s := range res.Skipped {
		held[s.Task] = s
	}
	for _, ref := range []string{"#40", "#41"} {
		s, ok := held[ref]
		if !ok || s.Kind != SkipNeedsPerson {
			t.Fatalf("%s: skip %+v, want needs_person", ref, s)
		}
		if n := s.Held(); len(n) != 1 || n[0].Detail != SkipNeedsPerson || !strings.Contains(n[0].Key, PathsKey(s.paths(t, r))) {
			t.Fatalf("%s: held notes %+v", ref, n)
		}
	}
	res = next(t, r, "builder-2")
	if res.Status != Wait || res.Task != nil || len(res.Skipped) != 2 || !strings.Contains(res.Reason, "Today") {
		t.Fatalf("only held tasks left: %+v", res)
	}
	// A changed Paths line is a new hold (a new task_held key).
	before := held["#40"].Held()[0].Key
	f2 := ideasFake()
	f2.issues[0].Body = "Paths: .github/**, docs/x.md"
	r2 := ideasRouter(t, f2, config.IdeasDecide)
	res = next(t, r2, "builder-1")
	for _, s := range res.Skipped {
		if s.Task == "#40" && s.Held()[0].Key == before {
			t.Fatal("a changed Paths line kept the old hold's key")
		}
	}
}

// paths is the Paths the router read for s's task.
func (s Skip) paths(t *testing.T, r *Router) []string {
	t.Helper()
	tasks, _, err := r.readTasks(context.Background(), "acme/app", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range tasks {
		if x.Ref == s.Task {
			return x.Paths
		}
	}
	t.Fatalf("no task %s", s.Task)
	return nil
}

// An allow for the task's current Paths line lets it go out and be
// claimed; one for an older line, allows that can't be read, or no allow
// store at all keep it held (fail closed).
func TestNeedsPersonAllow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	current := PathsKey([]string{".github/**"})
	for _, c := range []struct {
		name    string
		allows  func(context.Context, string, []string) (map[string]string, error)
		allowed bool
	}{
		{"allowed", func(_ context.Context, repo string, tasks []string) (map[string]string, error) {
			if repo != "acme/app" || !strings.Contains(strings.Join(tasks, ","), "#40") {
				t.Errorf("asked about %s %v", repo, tasks)
			}
			return map[string]string{"#40": current}, nil
		}, true},
		{"Paths line changed since", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#40": PathsKey([]string{"internal/**"})}, nil
		}, false},
		{"can't be read", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#40": current}, errors.New("database down")
		}, false},
		{"no allow store", nil, false},
	} {
		f := ideasFake()
		f.issues = f.issues[:1] // #40 only
		r := ideasRouter(t, f, config.IdeasDecide)
		r.TaskAllows = c.allows
		r.Log = slog.New(slog.DiscardHandler)
		res := next(t, r, "builder-1")
		if got := res.Task != nil && res.Task.Ref == "#40"; got != c.allowed {
			t.Fatalf("%s: next_task gave %+v, want handed out %v", c.name, res, c.allowed)
		}
		f2 := ideasFake()
		f2.issues = f2.issues[:1]
		r2 := ideasRouter(t, f2, config.IdeasDecide)
		r2.TaskAllows = c.allows
		r2.Log = r.Log
		cl, err := r2.Claim(ctx, "acme/app", "builder-2", "#40", []string{".github/workflows/ci.yml"})
		if err != nil {
			t.Fatal(err)
		}
		if got := cl.Status == Assigned; got != c.allowed {
			t.Fatalf("%s: claim_task gave %+v, want granted %v", c.name, cl, c.allowed)
		}
		if !c.allowed && (cl.Status != Wait || !strings.Contains(cl.Reason, "a person with write access must allow it on the repository's Today page") || cl.Lease != nil) {
			t.Fatalf("%s: refusal %+v", c.name, cl)
		}
	}
}

// claim_task holds only the ready task it names: work that isn't one of
// the ready tasks is claimed as before.
func TestNeedsPersonClaimOtherWork(t *testing.T) {
	t.Parallel()
	r := ideasRouter(t, ideasFake(), config.IdeasDecide)
	for _, task := range []string{"#42", "fix-login"} {
		if c, err := r.Claim(context.Background(), "acme/app", "builder-"+task, task, []string{"internal/" + task + "/x.go"}); err != nil || c.Status != Assigned {
			t.Fatalf("claim %s: %+v, %v", task, c, err)
		}
	}
}

// Up next and the dispatcher's free-task count (Queue) don't count a held
// task as ready: it waits for a person, so no agent is started for it.
func TestNeedsPersonQueue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ideas string
		ready int
	}{{config.IdeasAsk, 3}, {config.IdeasDecide, 1}} {
		r := ideasRouter(t, ideasFake(), c.ideas)
		q, err := r.Queue(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if q.Ready != c.ready {
			t.Fatalf("ideas %s: %d ready, want %d (%+v)", c.ideas, q.Ready, c.ready, q.Tasks)
		}
		for _, x := range q.Tasks {
			if held := x.WaitsFor == NeedsPersonWaits; held != (c.ideas == config.IdeasDecide && x.Ref != "#42") {
				t.Fatalf("ideas %s: %s waits for %q", c.ideas, x.Ref, x.WaitsFor)
			}
		}
	}
}

// A held task an open pull request of the repository's own already does is
// listed apart (#978), with that pull request, whoever opened it, drafts
// included (#1084), never as next work or in the counts: claim_task still
// asks for its allow, and claims it once allowed. A fork's pull request
// lists nothing.
func TestHeldInWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		set   func(*github.PullRequest)
		allow bool
		want  int
	}{
		{"an agent's", func(*github.PullRequest) {}, false, 1},
		{"allowed", func(*github.PullRequest) {}, true, 0},
		{"a fork's", func(p *github.PullRequest) { p.Head.Repo = &github.Repo{FullName: "eve/app"} }, false, 0},
		{"a person's", func(p *github.PullRequest) { p.Head.Ref, p.User.Login = "tidy", "ann" }, false, 1},
		{"a person's draft", func(p *github.PullRequest) { p.Head.Ref, p.User.Login, p.Draft = "tidy", "ann", true }, false, 1},
	} {
		f := ideasFake()
		pr := github.PullRequest{Number: 7, Closes: []int{40}}
		pr.Head.Ref, pr.User.Login = "claude/tidy-ci", "bot"
		pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		c.set(&pr)
		f.open = []github.PullRequest{pr}
		r := ideasRouter(t, f, config.IdeasDecide)
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			if !c.allow {
				return nil, nil
			}
			return map[string]string{"#40": PathsKey([]string{".github/**"})}, nil
		}
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if len(q.HeldInWork) != c.want || (c.want == 1 && (q.HeldInWork[0].Ref != "#40" || q.HeldInWork[0].WaitsFor != NeedsPersonWaits || q.HeldInWork[0].PR != 7)) {
			t.Errorf("%s: held in work %+v, want %d", c.name, q.HeldInWork, c.want)
		}
		if c.want == 1 && slices.ContainsFunc(q.Tasks, func(x Queued) bool { return x.Ref == "#40" }) {
			t.Errorf("%s: #40 listed as next work: %+v", c.name, q.Tasks)
		}
	}
}

// A person's own chat that opened the pull request before claiming its
// held task claims it as "person" once a person allows it (#1084), and not
// before: nothing gets looser.
func TestHeldInWorkClaimAfterAllow(t *testing.T) {
	t.Parallel()
	ctx := WithOwner(context.Background(), "ann")
	for _, allow := range []bool{false, true} {
		f := ideasFake()
		pr := github.PullRequest{Number: 7, Closes: []int{40}}
		pr.Head.Ref, pr.User.Login = "tidy", "ann"
		pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		f.open = []github.PullRequest{pr}
		r := ideasRouter(t, f, config.IdeasDecide)
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			if !allow {
				return nil, nil
			}
			return map[string]string{"#40": PathsKey([]string{".github/**"})}, nil
		}
		c, err := r.Claim(ctx, "acme/app", "person", "#40", []string{".github/**"})
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Status == Assigned; got != allow {
			t.Fatalf("allowed %v: claim %+v", allow, c)
		}
		if !allow && !strings.Contains(c.Reason, "Today") {
			t.Fatalf("not allowed: reason %q doesn't send to Today", c.Reason)
		}
	}
}

// With ideas at decide, a task whose Paths line can't be read is held with
// needs_person too: next_task records it and claim_task refuses it, even
// with an allow (the files it reaches can't be told).
func TestNeedsPersonUnreadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := "Paths: src/a.go, matching *_test.go and .github/x.yml"
	if _, bad := ParsePathsChecked(body); bad == "" {
		t.Fatalf("test body %q is read whole", body)
	}
	unreadable := func(ideas string) *Router {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = body
		r := ideasRouter(t, f, ideas)
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#40": PathsKey([]string{"src/a.go"})}, nil
		}
		return r
	}
	r := unreadable(config.IdeasDecide)
	res := next(t, r, "builder-1")
	if res.Task != nil || res.Status != Wait || len(res.Skipped) != 1 {
		t.Fatalf("got %+v, want a wait with #40 held", res)
	}
	s := res.Skipped[0]
	if s.Kind != SkipNeedsPerson || !strings.Contains(s.With, "can't be read") {
		t.Fatalf("skip %+v, want needs_person saying the line can't be read", s)
	}
	if n := s.Held(); len(n) != 1 || n[0].Detail != SkipNeedsPerson {
		t.Fatalf("held notes %+v", n)
	}
	cl, err := unreadable(config.IdeasDecide).Claim(ctx, "acme/app", "builder-2", "#40", []string{"src/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if cl.Status != Wait || cl.Lease != nil || !strings.Contains(cl.Reason, "must be corrected") ||
		!strings.Contains(cl.Reason, "won't release it") || strings.Contains(cl.Reason, "must allow it") {
		t.Fatalf("claim_task gave %+v, want refused, saying the line must be corrected and an allow won't do", cl)
	}
	if strings.Contains(s.With, "must allow it") || !strings.Contains(s.With, "won't release it") {
		t.Fatalf("skip %+v tells people an allow releases it", s)
	}
	// Up next says the line must be corrected, not that a person allows it.
	q, err := unreadable(config.IdeasDecide).Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Ready != 0 || len(q.Tasks) != 1 || q.Tasks[0].WaitsFor != NeedsFixWaits {
		t.Fatalf("queue %+v, want #40 waiting for its Paths line to be corrected", q)
	}
	// With ideas at ask it is skipped as before, with no needs_person.
	res = next(t, unreadable(config.IdeasAsk), "builder-1")
	if res.Task != nil || len(res.Skipped) != 1 || res.Skipped[0].Kind != "" {
		t.Fatalf("ideas ask: got %+v", res)
	}
	// Up next shows it held at ask too, and PathsUnread lists it (#3391).
	ra := unreadable(config.IdeasAsk)
	q, err = ra.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Ready != 0 || len(q.Tasks) != 1 || q.Tasks[0].WaitsFor != NeedsFixWaits {
		t.Fatalf("ideas ask: queue %+v, want #40 waiting for its Paths line to be corrected", q)
	}
	if got := ra.PathsUnread(ctx, "acme/app"); len(got) != 1 || got[0].Ref != "#40" || got[0].Entry == "" {
		t.Fatalf("PathsUnread = %+v, want #40 with its entry", got)
	}
}

// With ideas at decide, a Paths line with an entry read only in part (a
// path after the words that ended the entry's paths, or one that isn't
// valid) is held like one that can't be read: next_task records
// needs_person, and claim_task refuses it even with an allow for the paths
// that were read. With ideas at ask it goes out as before.
func TestNeedsPersonDroppedEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, body := range []string{
		"Paths: src/a.go and docs/AGENTS.md",
		"Paths: src/a.go plus .github/workflows/ci.yml",
		"Paths: src/a.go, x/../.mergepace.yml",
	} {
		paths, bad := ParsePathsChecked(body)
		if !slices.Equal(paths, []string{"src/a.go"}) || !bad.Dropped() {
			t.Fatalf("ParsePathsChecked(%q) = %q, %q, want src/a.go with an entry dropped", body, paths, bad)
		}
		router := func(ideas string) *Router {
			f := ideasFake()
			f.issues = f.issues[:1]
			f.issues[0].Body = body
			r := ideasRouter(t, f, ideas)
			r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
				return map[string]string{"#40": PathsKey([]string{"src/a.go"})}, nil
			}
			return r
		}
		res := next(t, router(config.IdeasDecide), "builder-1")
		if res.Task != nil || res.Status != Wait || len(res.Skipped) != 1 {
			t.Fatalf("%q: got %+v, want a wait with #40 held", body, res)
		}
		if s := res.Skipped[0]; s.Kind != SkipNeedsPerson || !strings.Contains(s.With, "can't be read: "+bad.Entry()+".") {
			t.Fatalf("%q: skip %+v, want needs_person naming the entry", body, s)
		}
		cl, err := router(config.IdeasDecide).Claim(ctx, "acme/app", "builder-2", "#40", []string{"src/a.go"})
		if err != nil {
			t.Fatal(err)
		}
		if cl.Status != Wait || cl.Lease != nil || !strings.Contains(cl.Reason, "must be corrected") || strings.Contains(cl.Reason, "must allow it") {
			t.Fatalf("%q: claim_task gave %+v, want refused, saying the line must be corrected", body, cl)
		}
		res = next(t, router(config.IdeasAsk), "builder-1")
		if res.Task == nil || res.Task.Ref != "#40" || !slices.Equal(res.Task.Paths, []string{"src/a.go"}) {
			t.Fatalf("%q: ideas ask: got %+v, want #40 as before", body, res)
		}
	}
}

// claim_task under decide doesn't trust the cached list to say a task is
// free: a task opened since the list was read, or whose Paths line was
// edited to a risky one, is refused; when the fresh read fails, the claim
// is refused too (fail closed). A ref no task source owns isn't read again.
func TestNeedsPersonClaimReadsFresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refused := func(t *testing.T, c Result, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != Wait || c.Lease != nil || !strings.Contains(c.Reason, want) {
			t.Fatalf("claim gave %+v, want refused with %q", c, want)
		}
	}
	const person = "a person with write access must allow it on the repository's Today page"
	fill := func(t *testing.T) (*fake, *Router) {
		t.Helper()
		f := ideasFake()
		f.issues = f.issues[2:] // #42 only
		r := ideasRouter(t, f, config.IdeasDecide)
		r.Log = slog.New(slog.DiscardHandler)
		if tasks, _, err := r.readTasks(ctx, "acme/app", false); err != nil || len(tasks) != 1 {
			t.Fatalf("filling the cache: %v, %v", tasks, err)
		}
		return f, r
	}

	t.Run("opened since", func(t *testing.T) {
		t.Parallel()
		f, r := fill(t)
		f.mu.Lock()
		f.issues = append(f.issues, github.Issue{Number: 43, Title: "CI", Body: "Paths: .github/**", CreatedAt: now})
		f.mu.Unlock()
		c, err := r.Claim(ctx, "acme/app", "builder-2", "#43", []string{".github/workflows/ci.yml"})
		refused(t, c, err, person)
	})
	t.Run("Paths edited to risky", func(t *testing.T) {
		t.Parallel()
		f, r := fill(t)
		f.mu.Lock()
		f.issues[0].Body = "Paths: internal/x/x.go, AGENTS.md"
		f.mu.Unlock()
		c, err := r.Claim(ctx, "acme/app", "builder-2", "#42", []string{"AGENTS.md"})
		refused(t, c, err, person)
	})
	t.Run("fresh read fails", func(t *testing.T) {
		t.Parallel()
		f, r := fill(t)
		f.mu.Lock()
		f.issuesErr = errors.New("host down")
		f.mu.Unlock()
		c, err := r.Claim(ctx, "acme/app", "builder-2", "#43", []string{".github/workflows/ci.yml"})
		refused(t, c, err, "Try again in a minute")
	})
	t.Run("not a task ref", func(t *testing.T) {
		t.Parallel()
		f, r := fill(t)
		f.mu.Lock()
		before := f.issueReads
		f.mu.Unlock()
		if c, err := r.Claim(ctx, "acme/app", "builder-2", "fix-login", []string{"internal/y/y.go"}); err != nil || c.Status != Assigned {
			t.Fatalf("claim fix-login: %+v, %v", c, err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.issueReads != before {
			t.Fatalf("task list read %d more times for a ref no source owns", f.issueReads-before)
		}
	})
}

// Fresh reads asked for at the same time are shared, so many agents
// claiming at once cost two reads, not one each; and a caller that asks
// while a read is in flight gets one that started after it asked.
func TestFreshReadShared(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Router{}
		var mu sync.Mutex
		reads := 0
		release := []chan struct{}{make(chan struct{}), make(chan struct{})}
		read := func(context.Context) ([]Task, error) {
			mu.Lock()
			reads++
			n := reads
			mu.Unlock()
			<-release[min(n, 2)-1]
			return []Task{{Ref: fmt.Sprintf("#%d", n)}}, nil
		}
		ctx := context.Background()
		const late = 20
		got := make(chan string, late+1)
		ask := func() {
			tasks, err := r.freshRead(ctx, "k", read)
			if err != nil || len(tasks) != 1 {
				t.Errorf("freshRead: %v, %v", tasks, err)
				got <- ""
				return
			}
			got <- tasks[0].Ref
		}
		go ask()
		synctest.Wait() // read #1 is in flight
		for range late {
			go ask()
		}
		synctest.Wait() // every late caller waits on read #1
		close(release[0])
		if ref := <-got; ref != "#1" {
			t.Fatalf("first caller got %q, want read #1", ref)
		}
		synctest.Wait() // read #2 is in flight, every late caller on it
		close(release[1])
		for range late {
			if ref := <-got; ref != "#2" {
				t.Fatalf("a caller asking during read #1 got %q, want read #2", ref)
			}
		}
		if reads != 2 {
			t.Fatalf("%d reads for %d callers, want 2", reads, late+1)
		}
	})
}

// The first tab is called Today: agent-facing text must not send people to
// the Overview.
func TestNeedsPersonTextSaysToday(t *testing.T) {
	t.Parallel()
	for _, s := range []string{needsPersonWith, needsPersonReason(Task{Ref: "#1"}), needsPersonReason(Task{Ref: "#1", PathsUnread: "x"})} {
		if strings.Contains(s, "Overview") || !strings.Contains(s, "Today") {
			t.Errorf("text should name Today, not Overview: %q", s)
		}
	}
}

// #4240's Paths line ended in a note in square brackets: its words were
// read as folders, so the task was held for a person to allow, and nothing
// said the line can't be read. It is held as unread now (#4272), at decide
// and at ask, and listed by PathsUnread; a "[!" class is still read and
// still counts.
func TestNeedsPersonSquareBracketNote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := "Paths: internal/web/stoprun.go, internal/store/repoids_test.go [planner, 2026-11-25: store files added for the review's fix, `RenameRepo` moving stopped starts]"
	const entry = "internal/store/repoids_test.go [planner"
	router := func(ideas string) *Router {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = body
		return ideasRouter(t, f, ideas)
	}
	res := next(t, router(config.IdeasDecide), "builder-1")
	if res.Task != nil || len(res.Skipped) != 1 {
		t.Fatalf("got %+v, want #40 held", res)
	}
	if s := res.Skipped[0]; s.Kind != SkipNeedsPerson || !strings.Contains(s.With, "can't be read: "+entry+".") || s.With == needsPersonWith {
		t.Fatalf("skip %+v, want the line named as unread, not waiting for an allow", s)
	}
	for _, ideas := range []string{config.IdeasDecide, config.IdeasAsk} {
		r := router(ideas)
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if q.Ready != 0 || len(q.Tasks) != 1 || q.Tasks[0].WaitsFor != NeedsFixWaits {
			t.Fatalf("%s: queue %+v, want #40 waiting for its Paths line to be corrected", ideas, q)
		}
		if got := r.PathsUnread(ctx, "acme/app"); len(got) != 1 || got[0].Ref != "#40" || got[0].Entry != entry {
			t.Fatalf("%s: PathsUnread = %+v, want #40 with %q", ideas, got, entry)
		}
	}
	// A "[!" class is read as before, and still counts as able to reach
	// agent rules.
	paths, bad := ParsePathsChecked("Paths: a/[ab].go, docs/[!x]*.md")
	if !slices.Equal(paths, []string{"a/[ab].go", "docs/[!x]*.md"}) || bad != "" || !NeedsPerson(paths) {
		t.Fatalf("got %q, %q, NeedsPerson %v; want both read and held", paths, bad, NeedsPerson(paths))
	}
}

// TaskAllowOf (the merge side, #4630) reads a task's allow as next_task
// does: allowed only for its Paths line as read now; another line, allows
// that can't be read, no allow store or a task it can't find count as not
// allowed (fail closed).
func TestTaskAllowOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	code := PathsKey([]string{"internal/x/x.go"})
	for _, c := range []struct {
		name    string
		ref     string
		allows  func(context.Context, string, []string) (map[string]string, error)
		found   bool
		allowed bool
	}{
		{"allowed", "#42", func(_ context.Context, repo string, tasks []string) (map[string]string, error) {
			if repo != "acme/app" || !slices.Equal(tasks, []string{"#42"}) {
				t.Errorf("asked about %s %v", repo, tasks)
			}
			return map[string]string{"#42": code}, nil
		}, true, true},
		{"not allowed", "#42", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{}, nil
		}, true, false},
		{"Paths line changed since", "#42", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#42": PathsKey([]string{"internal/**"})}, nil
		}, true, false},
		{"can't be read", "#42", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#42": code}, errors.New("database down")
		}, true, false},
		{"no allow store", "#42", nil, true, false},
		{"no such task", "#99", func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#99": code}, nil
		}, false, false},
	} {
		r := ideasRouter(t, ideasFake(), config.IdeasDecide)
		r.TaskAllows = c.allows
		r.Log = slog.New(slog.DiscardHandler)
		a, err := r.TaskAllowOf(ctx, "acme/app", c.ref)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if a.Found != c.found || a.Allowed != c.allowed {
			t.Errorf("%s: %+v, want found %v, allowed %v", c.name, a, c.found, c.allowed)
		}
		if c.found && a.Key != code {
			t.Errorf("%s: key %s, want the Paths line's %s", c.name, a.Key, code)
		}
	}
	// A task whose Paths line can't be read is never allowed.
	f := ideasFake()
	f.issues[2].Body = "Paths: src/a.go and docs/AGENTS.md"
	r := ideasRouter(t, f, config.IdeasDecide)
	r.TaskAllows = func(_ context.Context, _ string, tasks []string) (map[string]string, error) {
		return map[string]string{"#42": PathsKey([]string{"src/a.go"})}, nil
	}
	if a, err := r.TaskAllowOf(ctx, "acme/app", "#42"); err != nil || !a.Found || !a.Unread || a.Allowed {
		t.Errorf("unreadable Paths line: %+v %v, want found, unread, not allowed", a, err)
	}
}

// NeedsPersonChanged picks the changed files that steer agents, Mergepace
// or CI, in any folder and ignoring case.
func TestNeedsPersonChanged(t *testing.T) {
	t.Parallel()
	got := NeedsPersonChanged([]string{"internal/sim/AGENTS.md", "internal/sim/sim.go", ".github/workflows/ci.yml", "docs/agents/claude.md", ".mergepace.yml", "README.md"})
	want := []string{"internal/sim/AGENTS.md", ".github/workflows/ci.yml", "docs/agents/claude.md", ".mergepace.yml"}
	if !slices.Equal(got, want) {
		t.Errorf("NeedsPersonChanged = %v, want %v", got, want)
	}
	if got := NeedsPersonChanged([]string{"internal/x/x.go"}); len(got) != 0 {
		t.Errorf("plain code: %v", got)
	}
}

// The hold is decided on the files that exist (#4630): a glob or folder
// that reaches no agent rules, .mergepace.yml or CI file on the default
// branch goes out without an allow; one that reaches such a file, or an
// entry that names one (or a folder of them) directly, even before it
// exists, stays held. Matching ignores case, so docs/agents/claude.md
// counts as CLAUDE.md.
func TestNeedsPersonOnTheTree(t *testing.T) {
	t.Parallel()
	tree := []string{"internal/sim/sim.go", "internal/web/AGENTS.md", "docs/guide/a.md", "README.md", "go.mod"}
	for _, c := range []struct {
		paths string
		files []string
		held  bool
	}{
		{"internal/sim/**", tree, false},
		{"internal/sim", tree, false},        // a folder with no rules file
		{"internal/sim/*", tree, false},      // could be a folder: still none under it
		{"docs/**", tree, false},             // no rules file under docs yet
		{"internal/**", tree, true},          // internal/web/AGENTS.md
		{"internal/web", tree, true},         // the folder holds it
		{"internal/*/AGENTS.md", tree, true}, // matches it
		{"**/*.md", tree, true},              // the same
		{"**", tree, true},                   // the whole repository
		{"*.yml", tree, false},               // no .mergepace.yml there
		{"*.yml", append(tree, ".mergepace.yml"), true},
		{"docs/**", append(tree, "docs/AGENTS.md"), true},
		{"docs/**", append(tree, "docs/agents/claude.md"), true}, // any case
		{"docs/**", append(tree, "docs/.claude/settings.json"), true},
		{"src/**", append(tree, "src/.github/workflows/ci.yml"), true},
		{"internal/sim/AGENTS.md", tree, true},   // named directly: held before it exists
		{"internal/sim/claude.md", tree, true},   // any case
		{".github/workflows/ci.yml", tree, true}, // a CI file, named
		{".github", tree, true},                  // the CI folder, named
		{"tools/.claude", tree, true},            // an agent rules folder, named
		{".mergepace.yml", tree, true},
		{`internal\sim\x.go`, tree, true}, // read differently by different tools
		{"internal/{sim,web}/x.go", tree, true},
		{"docs/[!x]*.md", tree, true},
		{"internal/sim/sim.go", tree, false}, // reaches nothing, as before
	} {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = "Paths: " + c.paths
		r, _ := listedRouter(t, f, c.files...)
		r.Config.Ideas = config.IdeasDecide
		res := next(t, r, "builder-1")
		if got := res.Task == nil; got != c.held {
			t.Errorf("%q on %v: held %v, want %v (%+v)", c.paths, c.files, got, c.held, res)
		}
		if c.held && (len(res.Skipped) != 1 || res.Skipped[0].Kind != SkipNeedsPerson) {
			t.Errorf("%q: skipped %+v, want needs_person", c.paths, res.Skipped)
		}
	}
}

// A large repository's file list is read in full too: past 5,000 files every
// task with a folder in its Paths waited for a person.
func TestNeedsPersonOnALargeTree(t *testing.T) {
	t.Parallel()
	tree := []string{"internal/web/AGENTS.md"}
	for i := range 20_000 {
		tree = append(tree, fmt.Sprintf("internal/sim/p%d/f%05d.go", i%100, i))
	}
	for paths, held := range map[string]bool{"internal/sim/**": false, "internal/web/**": true} {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = "Paths: " + paths
		r, _ := listedRouter(t, f, tree...)
		r.Config.Ideas = config.IdeasDecide
		if res := next(t, r, "builder-1"); (res.Task == nil) != held {
			t.Errorf("%q: held %v, want %v (%+v)", paths, res.Task == nil, held, res.Skipped)
		}
	}
}

// A task the tree frees goes out on claim_task and counts as ready on the
// queue too; one it holds is refused and waits for a person.
func TestNeedsPersonOnTheTreeClaimAndQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		files []string
		held  bool
	}{
		{[]string{"internal/sim/sim.go"}, false},
		{[]string{"internal/sim/sim.go", "internal/sim/AGENTS.md"}, true},
	} {
		router := func() *Router {
			f := ideasFake()
			f.issues = f.issues[:1]
			f.issues[0].Body = "Paths: internal/sim/**"
			r, _ := listedRouter(t, f, c.files...)
			r.Config.Ideas = config.IdeasDecide
			return r
		}
		cl, err := router().Claim(ctx, "acme/app", "builder-1", "#40", []string{"internal/sim/**"})
		if err != nil {
			t.Fatal(err)
		}
		if got := cl.Status != Assigned; got != c.held {
			t.Errorf("%v: claim %+v, want held %v", c.files, cl, c.held)
		}
		q, err := router().Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if len(q.Tasks) != 1 || (q.Tasks[0].WaitsFor == NeedsPersonWaits) != c.held || (q.Ready == 1) == c.held {
			t.Errorf("%v: queue %+v, want held %v", c.files, q, c.held)
		}
	}
}

// When the tree can't be read (the head or the list fails, the host cut
// it short, or the source lists no files), the safe-side answer holds: a
// glob that could reach agent rules stays held (fail closed).
func TestNeedsPersonTreeUnreadable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		set  func(*listing)
	}{
		{"head can't be read", func(l *listing) { l.headErr = errors.New("host down") }},
		{"cut short", func(l *listing) { l.cut = true }},
	} {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = "Paths: internal/sim/**"
		r, l := listedRouter(t, f, "internal/sim/sim.go")
		r.Config.Ideas = config.IdeasDecide
		r.Log = slog.New(slog.DiscardHandler)
		c.set(l)
		if res := next(t, r, "builder-1"); res.Task != nil {
			t.Errorf("%s: handed out %+v, want held", c.name, res.Task)
		}
	}
	// No file list at all (a source without one).
	f := ideasFake()
	f.issues = f.issues[:1]
	f.issues[0].Body = "Paths: internal/sim/**"
	if res := next(t, ideasRouter(t, f, config.IdeasDecide), "builder-1"); res.Task != nil {
		t.Errorf("no file list: handed out %+v, want held", res.Task)
	}
	// The default branch not known yet (no snapshot read): held too.
	r, _ := listedRouter(t, ideasFake(), "internal/sim/sim.go")
	if files, ok := r.rulesFiles(context.Background(), "acme/app"); ok || files != nil {
		t.Errorf("with no branch known: %v, %v; want not readable", files, ok)
	}
}

// The rules files (folders included, lower case) are worked out once per
// tree.
func TestRulesFilesOncePerTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := listedRouter(t, baseFake(), "a/AGENTS.md", "a/x.go", ".GitHub/workflows/ci.yml")
	if _, err := r.Queue(ctx, "acme/app"); err != nil { // reads the branch
		t.Fatal(err)
	}
	got, ok := r.rulesFiles(ctx, "acme/app")
	if want := []string{".github", ".github/workflows", ".github/workflows/ci.yml", "a/agents.md"}; !ok || !slices.Equal(got, want) {
		t.Fatalf("rules files %v %v, want %v", got, ok, want)
	}
	again, _ := r.rulesFiles(ctx, "acme/app")
	if &again[0] != &got[0] {
		t.Fatal("worked out again for the same tree")
	}
}

// HeldBy names the file behind a hold as the branch spells it (#4696).
func TestHeldByNamesTheFile(t *testing.T) {
	t.Parallel()
	tree := []string{"internal/sim/sim.go", "docs/Agents.md", "docs/guide/a.md", "go.mod"}
	for _, c := range []struct {
		paths []string
		want  string
	}{
		{[]string{"internal/sim/**", "docs/**"}, "docs/Agents.md"},     // the entry that holds, the file as spelled
		{[]string{"internal/sim/**"}, ""},                              // holds nothing
		{[]string{"internal/sim/AGENTS.md"}, "internal/sim/AGENTS.md"}, // named, not there yet
		{[]string{"docs/{a,b}.md"}, "docs/{a,b}.md"},
		{nil, ""},
	} {
		r, _ := listedRouter(t, ideasFake(), tree...)
		r.Config.Ideas = config.IdeasDecide
		next(t, r, "builder-1") // reads the tree and learns the default branch
		if got := r.HeldBy(context.Background(), "acme/app", c.paths); got != c.want {
			t.Errorf("HeldBy(%v) = %q, want %q", c.paths, got, c.want)
		}
	}
}

// With ideas at decide, claim_task holds the claim's own paths too (#38):
// paths that could reach agent rules, .mergepace.yml or CI are refused
// unless each sits inside the Paths line of the task it claims, and that
// task is allowed or was never held. Under ask nothing changes.
func TestNeedsPersonClaimOwnPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	allowed40 := func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#40": PathsKey([]string{".github/**"})}, nil
	}
	for _, c := range []struct {
		name   string
		ideas  string
		allows func(context.Context, string, []string) (map[string]string, error)
		task   string
		paths  []string
		want   string // part of the refusal; empty: granted
	}{
		{"AGENTS.md under a free ref", config.IdeasDecide, nil, "my-own-work", []string{"AGENTS.md"}, "isn't one of the ready tasks"},
		{"CI under a safe listed task", config.IdeasDecide, nil, "#42", []string{"internal/x/x.go", ".github/**"}, "isn't in #42's Paths line"},
		{".mergepace.yml under a safe listed task", config.IdeasDecide, nil, "#42", []string{".mergepace.yml"}, ".mergepace.yml could change"},
		{"inside an allowed task's Paths", config.IdeasDecide, allowed40, "#40", []string{".github/workflows/ci.yml", ".github/actions/**"}, ""},
		{"partly outside an allowed task's Paths", config.IdeasDecide, allowed40, "#40", []string{".github/workflows/ci.yml", "AGENTS.md"}, "AGENTS.md could change"},
		{"leaves the allowed folder", config.IdeasDecide, allowed40, "#40", []string{".github/../AGENTS.md"}, "isn't in #40's Paths line"},
		{"plain code under a free ref", config.IdeasDecide, nil, "fix-login", []string{"internal/y/y.go"}, ""},
		{"ask: AGENTS.md under a free ref", config.IdeasAsk, nil, "my-own-work", []string{"AGENTS.md"}, ""},
		// Under ask the claim is granted, without the CI files: add_files'
		// rule leaves them out of a listed task's claim (claimfiles.go).
		{"ask: CI under a safe listed task", config.IdeasAsk, nil, "#42", []string{"internal/x/x.go", ".github/**"}, ""},
	} {
		r := ideasRouter(t, ideasFake(), c.ideas)
		r.TaskAllows = c.allows
		cl, err := r.Claim(ctx, "acme/app", "builder-1", c.task, c.paths)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.want == "" {
			if cl.Status != Assigned {
				t.Errorf("%s: %+v, want granted", c.name, cl)
			}
			continue
		}
		if cl.Status != Wait || cl.Lease != nil || !strings.Contains(cl.Reason, c.want) || !strings.Contains(cl.Reason, "Today page") {
			t.Errorf("%s: %+v, want refused with %q, saying how to allow it on Today", c.name, cl, c.want)
		}
	}
}

// A claim's own path into a task's Paths line that was never held (it
// reaches no rules file on the default branch) is granted when it reaches
// no rules file either. One naming a new rules file inside it is refused
// unless a person allowed the task (#310): a rules file counts before it
// exists. One the tree shows reaching a rules file outside it is refused.
func TestNeedsPersonClaimOwnPathsOnTheTree(t *testing.T) {
	t.Parallel()
	allowed40 := func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#40": PathsKey([]string{"internal/sim/**"})}, nil
	}
	allowedOld := func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#40": PathsKey([]string{"internal/other/**"})}, nil
	}
	unreadable := func(context.Context, string, []string) (map[string]string, error) {
		return nil, errors.New("database down")
	}
	for _, c := range []struct {
		name    string
		allows  func(context.Context, string, []string) (map[string]string, error)
		paths   []string
		granted bool
	}{
		{"new rules file, task never held", nil, []string{"internal/sim/AGENTS.md"}, false},
		{"new rules folder, task never held", nil, []string{"internal/sim/.claude/settings.json"}, false},
		{"new rules file with code, task never held", nil, []string{"internal/sim/sim.go", "internal/sim/CLAUDE.md"}, false},
		{"new rules file, task allowed", allowed40, []string{"internal/sim/AGENTS.md"}, true},
		{"new rules file, allowed for another Paths line", allowedOld, []string{"internal/sim/AGENTS.md"}, false},
		{"new rules file, allows unreadable", unreadable, []string{"internal/sim/AGENTS.md"}, false},
		{"folder with no rules file", nil, []string{"internal/sim/**"}, true},
		{"outside the task's Paths", nil, []string{"internal/web/**"}, false}, // internal/web/AGENTS.md
		{"plain code", nil, []string{"internal/web/x.go"}, true},
	} {
		f := ideasFake()
		f.issues = f.issues[:1]
		f.issues[0].Body = "Paths: internal/sim/**"
		r, _ := listedRouter(t, f, "internal/sim/sim.go", "internal/web/AGENTS.md")
		r.Config.Ideas = config.IdeasDecide
		r.TaskAllows = c.allows
		r.Log = slog.New(slog.DiscardHandler)
		cl, err := r.Claim(context.Background(), "acme/app", "builder-1", "#40", c.paths)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := cl.Status == Assigned; got != c.granted {
			t.Errorf("%s: %+v, want granted %v", c.name, cl, c.granted)
		}
		if !c.granted && cl.Lease != nil {
			t.Errorf("%s: refused with a lease %+v", c.name, cl.Lease)
		}
		if !c.granted && !strings.Contains(cl.Reason, "Today page") {
			t.Errorf("%s: reason %q doesn't say how to allow it on Today", c.name, cl.Reason)
		}
		if strings.HasPrefix(c.name, "new rules file, task never held") && !strings.Contains(cl.Reason, "no person allowed #40") {
			t.Errorf("%s: reason %q, want it to say no person allowed #40", c.name, cl.Reason)
		}
	}
}

// A claim's own risky paths can't be checked when the task list can't be
// read: refused (fail closed), under a free ref too.
func TestNeedsPersonClaimOwnPathsUnreadable(t *testing.T) {
	t.Parallel()
	f := ideasFake()
	f.issuesErr = errors.New("host down")
	r := ideasRouter(t, f, config.IdeasDecide)
	r.Log = slog.New(slog.DiscardHandler)
	for _, task := range []string{"my-own-work", "#42"} {
		cl, err := r.Claim(context.Background(), "acme/app", "builder-"+task, task, []string{"AGENTS.md"})
		if err == nil && cl.Status == Assigned {
			t.Errorf("%s: granted %+v with the task list unreadable", task, cl)
		}
	}
}

func TestInsidePaths(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		c     string
		paths []string
		want  bool
	}{
		{".github/workflows/ci.yml", []string{".github/**"}, true},
		{".github/**", []string{".github/**"}, true},
		{".github/workflows/*.yml", []string{".github"}, true},
		{"./.github/x.yml", []string{".github/"}, true},
		{"docs/AGENTS.md", []string{"docs/*.md"}, true},
		{"docs/sub/AGENTS.md", []string{"docs/*"}, true}, // docs/sub, a folder it matches
		{"docs/*.md", []string{"docs/*.md"}, true},
		{"docs/**/*.md", []string{"docs/*.md"}, false},
		{"AGENTS.md", []string{".github/**"}, false},
		{".GitHub/ci.yml", []string{".github/**"}, false}, // case counts
		{".github/../AGENTS.md", []string{".github/**"}, false},
		{`.github\ci.yml`, []string{".github/**"}, false},
		{".github/{a,b}.yml", []string{".github/**"}, false},
		{".github/x.yml", []string{`.github\**`}, false},
		{"", []string{"**"}, false},
	} {
		if got := insidePaths(c.c, c.paths); got != c.want {
			t.Errorf("insidePaths(%q, %v) = %v, want %v", c.c, c.paths, got, c.want)
		}
	}
}

// plannerRouter is a router whose one task, #70, counts only as one
// Mergepace wrote for a planner start, with Paths internal/x/x.go and
// ideas at ideas.
func plannerRouter(t *testing.T, ideas string) (*Router, *appLabelFake) {
	t.Helper()
	const body = "Paths: internal/x/x.go"
	src := newAppLabelFake(selfBot)
	src.issues[0].User.Login = selfBot
	src.issues[0].Body = body
	r := newRouter(t, src.fake)
	r.Src = src
	r.Config.Ideas = ideas
	r.TaskTexts = &textsFake{rows: map[string]TaskText{}}
	r.PlannerTasks = written("#70", body)
	r.SelfLogin = func(context.Context) string { return selfBot }
	r.Log = slog.New(slog.DiscardHandler)
	return r, src
}

// The merge side holds an agent's pull request where handing its task out
// holds it (#964): a pull request of a task Mergepace wrote for a planner
// that changes agent rules or CI (or whose list of changed files was cut)
// needs a person whatever the ideas setting says, until a person allows
// the task for its Paths line; when the tasks can't be read it needs a
// person too. A person's task with ideas at ask is left to the rules.
func TestPullNeedsPersonPlannerTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rules := []string{"internal/x/x.go", ".github/workflows/ci.yml"}
	for _, ideas := range []string{config.IdeasAsk, "", config.IdeasDecide} {
		r, _ := plannerRouter(t, ideas)
		cfg, err := r.cfg("acme/app")
		if err != nil {
			t.Fatal(err)
		}
		h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false)
		if !h.Needs || h.NoTask || !slices.Equal(h.Files, []string{".github/workflows/ci.yml"}) {
			t.Errorf("ideas %q, CI changed: %+v, want a person for the CI file", ideas, h)
		}
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", []string{"internal/x/x.go"}, true); !h.Needs {
			t.Errorf("ideas %q, a cut list: %+v, want a person", ideas, h)
		}
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", []string{"internal/x/x.go"}, false); h.Needs {
			t.Errorf("ideas %q, plain code: %+v, want none", ideas, h)
		}
		// Allowed for its Paths line as read now: the rules decide.
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			return map[string]string{"#70": PathsKey([]string{"internal/x/x.go"})}, nil
		}
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false); h.Needs {
			t.Errorf("ideas %q, allowed: %+v, want none", ideas, h)
		}
		// An allow that can't be read counts as none.
		r.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
			return nil, errors.New("database down")
		}
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false); !h.Needs {
			t.Errorf("ideas %q, allows unread: %+v, want a person", ideas, h)
		}
		// The tasks can't be read: a person.
		down, src := plannerRouter(t, ideas)
		src.issuesErr = errors.New("git host down")
		if h := down.PullNeedsPerson(ctx, "acme/app", cfg, "#70", rules, false); !h.Needs || h.NoTask {
			t.Errorf("ideas %q, tasks unread: %+v, want a person", ideas, h)
		}
	}
	// A person's task reaching CI with ideas at ask, and a pull request of
	// no task: the rules decide, as before.
	r := ideasRouter(t, ideasFake(), config.IdeasAsk)
	r.PlannerTasks = &plannerFake{}
	r.SelfLogin = func(context.Context) string { return selfBot }
	cfg, _ := r.cfg("acme/app")
	for _, task := range []string{"#40", "#99", ""} {
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, task, []string{"AGENTS.md"}, false); h.Needs {
			t.Errorf("ideas ask, task %q: %+v, want none", task, h)
		}
	}
	// With no planner tasks kept, nothing can count as a planner's.
	r.PlannerTasks = nil
	if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#40", []string{"AGENTS.md"}, true); h.Needs {
		t.Errorf("no planner store: %+v, want none", h)
	}
}

// With ideas at decide, a pull request of no task, or of one Mergepace
// can't find, needs a person with no allow to count (#4823).
func TestPullNeedsPersonDecideNoTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := ideasRouter(t, ideasFake(), config.IdeasDecide)
	r.Log = slog.New(slog.DiscardHandler)
	cfg, _ := r.cfg("acme/app")
	for _, task := range []string{"", "#99"} {
		if h := r.PullNeedsPerson(ctx, "acme/app", cfg, task, []string{".mergepace.yml"}, false); !h.Needs || !h.NoTask {
			t.Errorf("task %q: %+v, want a person, no task", task, h)
		}
	}
	if h := r.PullNeedsPerson(ctx, "acme/app", cfg, "#42", []string{"AGENTS.md"}, false); !h.Needs || h.NoTask {
		t.Errorf("#42 not allowed: %+v, want a person", h)
	}
}
