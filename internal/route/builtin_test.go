package route

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskform"
)

// memTasks is an OwnTaskStore in memory, with the store's rules for a
// resend (open: updated; done: ignored) and New. err, when set, is every
// put's and remove's answer (the store's limits).
type memTasks struct {
	mu    sync.Mutex
	tasks map[string]store.OwnTask // lower(repo) + "\x00" + ref
	err   error
	puts  int
}

func (m *memTasks) key(repo, ref string) string { return strings.ToLower(repo) + "\x00" + ref }

func (m *memTasks) PutOwnTask(_ context.Context, t store.OwnTask, opts store.OwnTaskPut, now time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	if m.err != nil {
		return "", m.err
	}
	if m.tasks == nil {
		m.tasks = map[string]store.OwnTask{}
	}
	k := m.key(t.Repo, t.Ref)
	old, ok := m.tasks[k]
	if opts.Edit != nil {
		edited, did, err := store.EditOwnTask(old, ok, opts.Edit, t.By, now)
		if did == store.OwnTaskUpdated {
			m.tasks[k] = edited
		}
		return did, err
	}
	switch {
	case ok && opts.New:
		return "", store.ErrOwnTaskTaken
	case ok && old.State == store.OwnTaskDone:
		return store.OwnTaskIgnored, nil
	case ok:
		if opts.KeepOrder {
			t.Order = old.Order
		}
		t.State, t.Changed = store.OwnTaskOpen, now
		m.tasks[k] = t
		return store.OwnTaskUpdated, nil
	}
	t.Repo, t.State, t.Changed = strings.ToLower(t.Repo), store.OwnTaskOpen, now
	m.tasks[k] = t
	return store.OwnTaskAdded, nil
}

func (m *memTasks) RemoveOwnTask(_ context.Context, repo, ref string, _ time.Time) (store.OwnTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return store.OwnTask{}, m.err
	}
	t, ok := m.tasks[m.key(repo, ref)]
	switch {
	case !ok:
		return store.OwnTask{}, store.ErrOwnTaskNotFound
	case t.State == store.OwnTaskDone:
		return store.OwnTask{}, store.ErrOwnTaskIsDone
	}
	delete(m.tasks, m.key(repo, ref))
	return t, nil
}

func (m *memTasks) DoneOwnTask(_ context.Context, repo, ref, by string, now time.Time) (store.OwnTask, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[m.key(repo, ref)]
	if !ok || t.State == store.OwnTaskDone {
		return store.OwnTask{}, false, nil
	}
	t.State, t.DoneAt, t.By = store.OwnTaskDone, now, by
	m.tasks[m.key(repo, ref)] = t
	return t, true, nil
}

func (m *memTasks) OpenOwnTasks(_ context.Context, repo string, limit int) ([]store.OwnTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.OwnTask
	for _, t := range m.tasks {
		if t.Repo == strings.ToLower(repo) && t.State == store.OwnTaskOpen {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b store.OwnTask) int {
		if c := a.Order.Compare(b.Order); c != 0 {
			return c
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

var builtinT0 = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)

func newBuiltin(m *memTasks) (*Builtin, *[]string, *events.Log) {
	var invalidated []string
	log := &events.Log{}
	b := &Builtin{Store: m, Events: log, Now: func() time.Time { return builtinT0 },
		Invalidate: func(repo string) { invalidated = append(invalidated, repo) },
		Others:     []TaskSource{GitHubIssues{}}}
	return b, &invalidated, log
}

func taskCode(err error) string {
	var te *TaskError
	if errors.As(err, &te) {
		return te.Code
	}
	return ""
}

// The caller's ID is the ref when it is in the built-in form; any other
// ID, or none, gets "mp-" and 6 hex characters; "#" refs, refs over 50
// characters and refs another source owns are refused.
func TestBuiltinRefRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, _, _ := newBuiltin(&memTasks{})
	b.Others = append(b.Others, listSource{name: "linear", owns: func(ref string) bool { return strings.HasPrefix(ref, "LIN-") }})
	b.Rand = bytes.NewReader([]byte{0x7f, 0x3c, 0x1a, 0xab, 0xcd, 0xef, 1, 2, 3, 4, 5, 6})
	fifty := strings.Repeat("a", 40) + "-123456789"
	for _, ref := range []string{"ABC-123", "x", "build_7-a", fifty, " Spaced-1 "} {
		res, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: ref, Title: "t"})
		if err != nil || res.Ref != strings.TrimSpace(ref) || res.Did != TaskWasAdded {
			t.Errorf("ref %q: %+v %v", ref, res, err)
		}
	}
	made := []string{"mp-7f3c1a", "mp-abcdef", "mp-010203", "mp-040506"}
	for i, ref := range []string{"", " ", "", ""} {
		res, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: ref, Title: "t"})
		if err != nil || res.Ref != made[i] {
			t.Errorf("ref %q: got %+v %v, want %s", ref, res, err, made[i])
		}
		if !b.Owns(res.Ref) {
			t.Errorf("a made ref %q isn't in the built-in form", res.Ref)
		}
	}
	for ref, code := range map[string]string{
		"#12":                    TaskInvalid,
		"#":                      TaskInvalid,
		fifty + "1":              TaskInvalid, // 51 characters
		strings.Repeat("é", 51):  TaskInvalid,
		"LIN-482":                TaskConflict, // another source's form
		"lin-482":                "",           // not the other source's form
		strings.Repeat("é", 50):  TaskInvalid,  // not the built-in form
		"1abc":                   TaskInvalid,
		"bad id!!":               TaskInvalid,
		strings.Repeat("a", 41):  TaskInvalid,
		"ABC-123-456-7890123456": "", // the form allows it
	} {
		b.Rand = bytes.NewReader([]byte{0, 0, byte(len(ref)), 9, 9, 9})
		_, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: ref, Title: "t"})
		if got := taskCode(err); got != code || (code == "" && err != nil) {
			t.Errorf("ref %q: %v (code %q), want code %q", ref, err, got, code)
		}
	}
	if b.Owns("#12") || b.Owns("1abc") || !b.Owns("LIN-482") || b.Name() != config.SourceBuiltin {
		t.Error("Owns or Name")
	}
}

// A ref Mergepace makes is made again when it is taken or another source
// owns it, a few times at most.
func TestBuiltinMadeRefTakenOrOwned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	b.Others = append(b.Others, listSource{name: "other", owns: func(ref string) bool { return ref == "mp-000002" }})
	b.Rand = bytes.NewReader([]byte{0, 0, 1})
	if res, err := b.Put(ctx, "acme/app", "octo", TaskInput{Title: "first"}); err != nil || res.Ref != "mp-000001" {
		t.Fatalf("first: %+v %v", res, err)
	}
	// mp-000001 is taken, mp-000002 is the other source's: mp-000003.
	b.Rand = bytes.NewReader([]byte{0, 0, 1, 0, 0, 2, 0, 0, 3})
	if res, err := b.Put(ctx, "acme/app", "octo", TaskInput{Title: "second"}); err != nil || res.Ref != "mp-000003" || res.Did != TaskWasAdded {
		t.Fatalf("second: %+v %v", res, err)
	}
	// Taken every time: refused, nothing kept.
	b.Rand = bytes.NewReader(bytes.Repeat([]byte{0, 0, 1}, builtinRefTries+1))
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Title: "third"}); err == nil {
		t.Fatal("no free ref, no error")
	}
	if len(m.tasks) != 2 || m.tasks[m.key("acme/app", "mp-000001")].Title != "first" {
		t.Fatalf("tasks = %+v", m.tasks)
	}
}

// Each limit: just under goes in, just over is refused with a plain error
// that says what to fix, and nothing is kept.
func TestBuiltinLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	manyPaths := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, "dir/"+strings.Repeat("x", i+1)+".go")
		}
		return out
	}
	ok := TaskInput{Ref: "A-1", Title: "Do it"}
	for name, c := range map[string]struct {
		in   func(TaskInput) TaskInput
		fail string // a word the error has; "" when it goes in
	}{
		"title 200":                {func(in TaskInput) TaskInput { in.Title = strings.Repeat("é", 200); return in }, ""},
		"title 201":                {func(in TaskInput) TaskInput { in.Title = strings.Repeat("é", 201); return in }, "200"},
		"no title":                 {func(in TaskInput) TaskInput { in.Title = "  "; return in }, "Add a title"},
		"title with NUL":           {func(in TaskInput) TaskInput { in.Title = "a\x00b"; return in }, "NUL"},
		"title not UTF-8":          {func(in TaskInput) TaskInput { in.Title = "a\xffb"; return in }, "UTF-8"},
		"done-when 10,000":         {func(in TaskInput) TaskInput { in.DoneWhen = strings.Repeat("d", 10000); return in }, ""},
		"done-when 10,001":         {func(in TaskInput) TaskInput { in.DoneWhen = strings.Repeat("d", 10001); return in }, "10,000"},
		"no URL":                   {func(in TaskInput) TaskInput { in.URL = ""; return in }, ""},
		"https URL":                {func(in TaskInput) TaskInput { in.URL = "https://linear.app/acme/issue/ABC-1"; return in }, ""},
		"http URL":                 {func(in TaskInput) TaskInput { in.URL = "http://tracker.example/1"; return in }, ""},
		"javascript URL":           {func(in TaskInput) TaskInput { in.URL = "javascript:alert(1)"; return in }, "http://"},
		"ftp URL":                  {func(in TaskInput) TaskInput { in.URL = "ftp://files.example/x"; return in }, "http://"},
		"URL without host":         {func(in TaskInput) TaskInput { in.URL = "https:///x"; return in }, "http://"},
		"URL with a space":         {func(in TaskInput) TaskInput { in.URL = "https://a.example/x y"; return in }, "http://"},
		"URL 2,000":                {func(in TaskInput) TaskInput { in.URL = "https://a.example/" + strings.Repeat("x", 1982); return in }, ""},
		"URL 2,001":                {func(in TaskInput) TaskInput { in.URL = "https://a.example/" + strings.Repeat("x", 1983); return in }, "2,000"},
		"valid paths":              {func(in TaskInput) TaskInput { in.Paths = []string{"api/users.go", "web/**"}; return in }, ""},
		"path with ..":             {func(in TaskInput) TaskInput { in.Paths = []string{"api/users.go", "../etc/passwd"}; return in }, "Path 2"},
		"empty path":               {func(in TaskInput) TaskInput { in.Paths = []string{" "}; return in }, "Path 1"},
		"absolute path":            {func(in TaskInput) TaskInput { in.Paths = []string{"/etc/passwd"}; return in }, "Path 1"},
		"50 paths":                 {func(in TaskInput) TaskInput { in.Paths = manyPaths(MaxPaths); return in }, ""},
		"51 paths":                 {func(in TaskInput) TaskInput { in.Paths = manyPaths(MaxPaths + 1); return in }, "at most 50"},
		"priority 0":               {func(in TaskInput) TaskInput { in.Priority = 0; return in }, ""},
		"priority 3":               {func(in TaskInput) TaskInput { in.Priority = 3; return in }, ""},
		"priority 4":               {func(in TaskInput) TaskInput { in.Priority = 4; return in }, "0 to 3"},
		"priority -1":              {func(in TaskInput) TaskInput { in.Priority = -1; return in }, "0 to 3"},
		"ref 50 in the form":       {func(in TaskInput) TaskInput { in.Ref = strings.Repeat("a", 40) + "-123456789"; return in }, ""},
		"ref 51":                   {func(in TaskInput) TaskInput { in.Ref = strings.Repeat("a", 51); return in }, "50"},
		"ref owned by GitHub":      {func(in TaskInput) TaskInput { in.Ref = "#12"; return in }, "GitHub"},
		"created_at in the future": {func(in TaskInput) TaskInput { in.CreatedAt = builtinT0.Add(time.Hour); return in }, ""},
	} {
		m := &memTasks{}
		b, _, _ := newBuiltin(m)
		_, err := b.Put(ctx, "acme/app", "octo", c.in(ok))
		switch {
		case c.fail == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.fail != "" && (taskCode(err) != TaskInvalid || !strings.Contains(err.Error(), c.fail)):
			t.Errorf("%s: %v, want an invalid error with %q", name, err, c.fail)
		case c.fail != "" && (len(m.tasks) != 0 || m.puts != 0):
			t.Errorf("%s: kept %+v", name, m.tasks)
		}
	}
	// Duplicate paths are kept once.
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "A-1", Title: "t", Paths: []string{"a.go", " a.go", "b/**"}}); err != nil {
		t.Fatal(err)
	}
	if got := m.tasks[m.key("acme/app", "A-1")].Paths; !reflect.DeepEqual(got, []string{"a.go", "b/**"}) {
		t.Fatalf("paths = %v", got)
	}
	// A created_at ahead of now is now.
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "B-1", Title: "t", CreatedAt: builtinT0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := m.tasks[m.key("acme/app", "B-1")].Order; !got.Equal(builtinT0) {
		t.Fatalf("future created_at kept as %v", got)
	}

	// The store's limits: a full list and too many changes, each in plain
	// words, as their own codes.
	for storeErr, want := range map[error]struct{ code, text string }{
		store.ErrOwnTasksFull:    {TaskFull, "already has 1,000 open tasks"},
		store.ErrOwnTaskRate:     {TaskRate, "60 times in the last minute"},
		store.ErrOwnTaskNotFound: {TaskNotFound, "no task with that ref"},
		store.ErrOwnTaskIsDone:   {TaskInvalid, "is done"},
	} {
		b, inv, _ := newBuiltin(&memTasks{err: storeErr})
		_, err := b.Put(ctx, "acme/app", "octo", ok)
		if taskCode(err) != want.code || !strings.Contains(err.Error(), want.text) {
			t.Errorf("put %v: %v (%s), want %s with %q", storeErr, err, taskCode(err), want.code, want.text)
		}
		if err := b.Remove(ctx, "acme/app", "octo", "A-1"); taskCode(err) != want.code {
			t.Errorf("remove %v: %v", storeErr, err)
		}
		if len(*inv) != 0 {
			t.Errorf("%v: invalidated %v", storeErr, *inv)
		}
	}
	b, _, _ = newBuiltin(&memTasks{err: store.ErrOwnTasksFull})
	b.MaxOpen = func(string) int { return 25 }
	if _, err := b.Put(ctx, "acme/app", "octo", ok); err == nil || !strings.Contains(err.Error(), "25 open tasks") {
		t.Errorf("full at a setting of 25: %v", err)
	}
	// A failure of the store that isn't a limit is passed on as it is.
	boom := errors.New("connection lost")
	b, _, _ = newBuiltin(&memTasks{err: boom})
	if _, err := b.Put(ctx, "acme/app", "octo", ok); !errors.Is(err, boom) || taskCode(err) != "" {
		t.Errorf("store failure: %v", err)
	}
	// No store: every call fails, nothing is listed.
	var none Builtin
	if _, err := none.Tasks(ctx, "acme/app"); err == nil {
		t.Error("Tasks without a store")
	}
	if _, err := none.Put(ctx, "acme/app", "octo", ok); err == nil {
		t.Error("Put without a store")
	}
}

// Sent again: an open task is updated (its place kept when no created_at
// is sent), a done one is left as it is, never opened again. Each change,
// and only a change, drops the router's cache and records who made it.
func TestBuiltinResendAndDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &memTasks{}
	b, inv, log := newBuiltin(m)
	written := builtinT0.Add(-time.Hour)
	if _, err := b.Put(ctx, "Acme/App", "octo", TaskInput{Ref: "ABC-1", Title: "First", CreatedAt: written, Paths: []string{"a/**"}, DoneWhen: "it works", Priority: 2, URL: "https://t.example/1"}); err != nil {
		t.Fatal(err)
	}
	res, err := b.Put(ctx, "acme/app", "key:ci", TaskInput{Ref: "ABC-1", Title: "First, edited"})
	if err != nil || res.Did != TaskWasUpdated {
		t.Fatalf("resend open: %+v %v", res, err)
	}
	tasks, err := b.Tasks(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := []Task{{Ref: "ABC-1", Title: "First, edited", Paths: []string{}, Order: written, SourceName: "builtin"}}
	if !reflect.DeepEqual(tasks, want) {
		t.Fatalf("tasks = %+v\nwant %+v", tasks, want)
	}
	// Done on merge: once, by Mergepace.
	if err := b.Done(ctx, "acme/app", "ABC-1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Done(ctx, "acme/app", "ABC-1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Done(ctx, "acme/app", "#12"); err != nil {
		t.Fatal(err)
	}
	if tasks, _ := b.Tasks(ctx, "acme/app"); len(tasks) != 0 {
		t.Fatalf("open after done: %+v", tasks)
	}
	res, err = b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "ABC-1", Title: "Again"})
	if err != nil || res.Did != TaskWasIgnored {
		t.Fatalf("resend done: %+v %v", res, err)
	}
	if got := m.tasks[m.key("acme/app", "ABC-1")]; got.State != store.OwnTaskDone || got.Title != "First, edited" {
		t.Fatalf("done task changed: %+v", got)
	}
	// Removed.
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "ABC-2", Title: "Second"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(ctx, "acme/app", "octo", "ABC-2"); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(ctx, "acme/app", "octo", "not a ref"); taskCode(err) != TaskNotFound {
		t.Fatalf("remove of no ref: %v", err)
	}
	if !reflect.DeepEqual(*inv, []string{"Acme/App", "acme/app", "acme/app", "acme/app", "acme/app"}) {
		t.Fatalf("invalidated %v", *inv)
	}
	pending, _ := log.Pending()
	var got []string
	for _, e := range pending {
		got = append(got, e.Kind+" "+e.Agent+" "+e.Task+" "+e.Detail)
	}
	wantEvents := []string{
		"task_added octo ABC-1 First",
		"task_changed key:ci ABC-1 First, edited",
		"task_done mergepace ABC-1 First, edited",
		"task_added octo ABC-2 Second",
		"task_removed octo ABC-2 Second",
	}
	if !reflect.DeepEqual(got, wantEvents) {
		t.Fatalf("events:\n%v\nwant\n%v", strings.Join(got, "\n"), strings.Join(wantEvents, "\n"))
	}
	for _, e := range pending {
		if strings.Contains(e.Detail, "it works") || strings.Contains(e.Detail, "t.example") || e.Paths != "" {
			t.Fatalf("event keeps more than the ref and title: %+v", e)
		}
	}
}

// Through the router: the built-in list is read only when turned on, its
// tasks are ordered with GitHub's (priority, then age, then ref), and a
// change is seen at once, though the router keeps its read 60 seconds.
func TestBuiltinThroughTheRouter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	f.open = nil
	f.issues = []github.Issue{
		{Number: 10, Title: "Old issue", Body: "Paths: a/**", CreatedAt: builtinT0.Add(-3 * time.Hour)},
		{Number: 11, Title: "New issue", Body: "Paths: b/**", CreatedAt: builtinT0.Add(-time.Hour)},
	}
	r := newRouter(t, f)
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	b.Invalidate = r.Invalidate
	r.TaskSources = []TaskSource{GitHubIssues{}, b}
	b.Others = r.TaskSources
	queue := func() []string {
		t.Helper()
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, t := range q.Tasks {
			refs = append(refs, t.Ref)
		}
		return refs
	}
	for _, in := range []TaskInput{
		{Ref: "TWO-1", Title: "Middle", CreatedAt: builtinT0.Add(-2 * time.Hour), Paths: []string{"c/**"}},
		{Ref: "URG-1", Title: "Urgent", CreatedAt: builtinT0, Priority: 3, Paths: []string{"d/**"}},
		{Ref: "SAME-1", Title: "Same age as #11", CreatedAt: builtinT0.Add(-time.Hour), Paths: []string{"e/**"}},
	} {
		if _, err := b.Put(ctx, "acme/app", "octo", in); err != nil {
			t.Fatal(err)
		}
	}

	// Sources says nothing (no saved settings): the list stays off.
	if got := queue(); !reflect.DeepEqual(got, []string{"#10", "#11"}) {
		t.Fatalf("builtin off by default: %v", got)
	}
	r.Config.Tasks.Sources = []string{config.SourceGitHub, config.SourceBuiltin}
	want := []string{"URG-1", "#10", "TWO-1", "#11", "SAME-1"}
	if got := queue(); !reflect.DeepEqual(got, want) {
		t.Fatalf("queue = %v, want %v", got, want)
	}
	// Only the built-in list on: GitHub's issues aren't read.
	r.Config.Tasks.Sources = []string{config.SourceBuiltin}
	if got := queue(); !reflect.DeepEqual(got, []string{"URG-1", "TWO-1", "SAME-1"}) {
		t.Fatalf("builtin only: %v", got)
	}

	// The router keeps its read: a task written to the store behind its
	// back isn't seen; one added through Builtin is, at once.
	m.mu.Lock()
	m.tasks[m.key("acme/app", "BEHIND-1")] = store.OwnTask{Repo: "acme/app", Ref: "BEHIND-1", Title: "x", State: store.OwnTaskOpen, Order: builtinT0.Add(-10 * time.Hour)}
	m.mu.Unlock()
	if got := queue(); slices.Contains(got, "BEHIND-1") {
		t.Fatalf("the router's cache wasn't used: %v", got)
	}
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "NEW-1", Title: "New", Paths: []string{"f/**"}, CreatedAt: builtinT0.Add(-20 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := queue(); len(got) == 0 || got[1] != "NEW-1" {
		t.Fatalf("after a change: %v", got)
	}
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != "URG-1" || res.Task.SourceName != "builtin" || !reflect.DeepEqual(res.Lease.Paths, []string{"d/**"}) {
		t.Fatalf("next: %+v %v", res, err)
	}
	if err := b.Done(ctx, "acme/app", "NEW-1"); err != nil {
		t.Fatal(err)
	}
	if got := queue(); slices.Contains(got, "NEW-1") {
		t.Fatalf("done task still listed: %v", got)
	}
	// "#11" belongs to GitHub, also through the server's GitHub source.
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "#11", Title: "x"}); taskCode(err) != TaskInvalid {
		t.Fatalf("#11: %v", err)
	}
}

// Edit changes only the fields named, checks them as Put does, never adds
// a task, and answers a removed or done task as not found.
func TestBuiltinEdit(t *testing.T) {
	t.Parallel()
	m := &memTasks{}
	b := &Builtin{Store: m}
	ctx := context.Background()
	if _, err := b.Put(ctx, "acme/app", "api", TaskInput{Ref: "ENG-1", Title: "Old", DoneWhen: "Works", Priority: 1, Paths: []string{"a/**"}}); err != nil {
		t.Fatal(err)
	}
	title, prio := "New", 3
	if err := b.Edit(ctx, "acme/app", "api", "ENG-1", TaskPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if err := b.Edit(ctx, "acme/app", "api", "ENG-1", TaskPatch{Priority: &prio}); err != nil {
		t.Fatal(err)
	}
	got := m.tasks[m.key("acme/app", "ENG-1")]
	if got.Title != "New" || got.Priority != 3 || got.DoneWhen != "Works" || len(got.Paths) != 1 {
		t.Fatalf("edited task: %+v", got)
	}
	empty := " "
	var te *TaskError
	if err := b.Edit(ctx, "acme/app", "api", "ENG-1", TaskPatch{Title: &empty}); !errors.As(err, &te) || te.Code != TaskInvalid {
		t.Fatalf("empty title: %v", err)
	}
	if m.tasks[m.key("acme/app", "ENG-1")].Title != "New" {
		t.Fatal("a refused edit changed the task")
	}
	for _, ref := range []string{"ENG-9", "#12"} {
		if err := b.Edit(ctx, "acme/app", "api", ref, TaskPatch{Title: &title}); !errors.As(err, &te) || te.Code != TaskNotFound {
			t.Fatalf("edit of %s: %v", ref, err)
		}
	}
	d := m.tasks[m.key("acme/app", "ENG-1")]
	d.State = store.OwnTaskDone
	m.tasks[m.key("acme/app", "ENG-1")] = d
	if err := b.Edit(ctx, "acme/app", "api", "ENG-1", TaskPatch{Title: &title}); !errors.As(err, &te) || te.Code != TaskNotFound {
		t.Fatalf("edit of a done task: %v", err)
	}
	if len(m.tasks) != 1 {
		t.Fatalf("an edit added a task: %+v", m.tasks)
	}
}

// Each refusal of one field names it (TaskError.Field), from Put and from
// Edit alike, so a page can say it next to that field; a refusal of the
// whole list names none.
func TestBuiltinRefusalNamesField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ok := TaskInput{Ref: "A-1", Title: "Do it"}
	field := func(err error) string {
		var te *TaskError
		if !errors.As(err, &te) {
			return "not a TaskError"
		}
		return te.Field
	}
	for name, c := range map[string]struct {
		in   func(TaskInput) TaskInput
		want string
	}{
		"no title":         {func(in TaskInput) TaskInput { in.Title = " "; return in }, TaskFieldTitle},
		"long title":       {func(in TaskInput) TaskInput { in.Title = strings.Repeat("t", 201); return in }, TaskFieldTitle},
		"long done-when":   {func(in TaskInput) TaskInput { in.DoneWhen = strings.Repeat("d", 10001); return in }, TaskFieldDoneWhen},
		"bad URL":          {func(in TaskInput) TaskInput { in.URL = "ftp://x.example/"; return in }, TaskFieldURL},
		"URL with NUL":     {func(in TaskInput) TaskInput { in.URL = "https://x.example/\x00"; return in }, TaskFieldURL},
		"bad path":         {func(in TaskInput) TaskInput { in.Paths = []string{"../x"}; return in }, TaskFieldPaths},
		"priority 4":       {func(in TaskInput) TaskInput { in.Priority = 4; return in }, TaskFieldPriority},
		"GitHub ref":       {func(in TaskInput) TaskInput { in.Ref = "#3"; return in }, TaskFieldRef},
		"long ref":         {func(in TaskInput) TaskInput { in.Ref = strings.Repeat("r", 51); return in }, TaskFieldRef},
		"another's ref":    {func(in TaskInput) TaskInput { in.Ref = "OTHER-1"; return in }, TaskFieldRef},
		"title and others": {func(in TaskInput) TaskInput { in.Title = ""; in.Priority = 9; return in }, TaskFieldTitle},
	} {
		m := &memTasks{}
		b, _, _ := newBuiltin(m)
		b.Others = append(b.Others, ownsPrefix{"OTHER-"})
		if _, err := b.Put(ctx, "acme/app", "octo", c.in(ok)); field(err) != c.want {
			t.Errorf("%s: field %q (%v), want %q", name, field(err), err, c.want)
		}
	}
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	if _, err := b.Put(ctx, "acme/app", "octo", ok); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("d", 10001)
	if err := b.Edit(ctx, "acme/app", "octo", "A-1", TaskPatch{DoneWhen: &long}); field(err) != TaskFieldDoneWhen {
		t.Errorf("edit: field %q (%v), want done_when", field(err), err)
	}
	if err := b.Edit(ctx, "acme/app", "octo", "NOPE-1", TaskPatch{DoneWhen: &long}); taskCode(err) != TaskNotFound || field(err) != "" {
		t.Errorf("edit of no task: %q %q (%v), want not_found and no field", taskCode(err), field(err), err)
	}
}

// ownsPrefix is a task source that owns the refs starting with its prefix.
type ownsPrefix struct{ prefix string }

func (o ownsPrefix) Name() string                                  { return "other" }
func (o ownsPrefix) Owns(ref string) bool                          { return strings.HasPrefix(ref, o.prefix) }
func (o ownsPrefix) Tasks(context.Context, string) ([]Task, error) { return nil, nil }
func (o ownsPrefix) Done(context.Context, string, string) error    { return nil }

func (m *memTasks) OwnTaskFor(_ context.Context, repo, ref string) (store.OwnTask, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[m.key(repo, ref)]
	return t, ok, nil
}

// The task that adds missing files is handed out whatever the sources are,
// with the list off for people's tasks; the list's other tasks still aren't.
func TestRepoFilesTaskHandedOutWithBuiltinOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	f.open = nil
	f.issues = nil
	r := newRouter(t, f)
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	b.Invalidate = r.Invalidate
	r.TaskSources = []TaskSource{GitHubIssues{}, b}
	b.Others = r.TaskSources
	for _, in := range []TaskInput{
		{Ref: RepoFilesRef, Title: "Add missing repository files: AGENTS.md", Paths: []string{"AGENTS.md"}},
		{Ref: "OTHER-1", Title: "A person's task", Paths: []string{"x/**"}},
	} {
		if _, err := b.Put(ctx, "acme/app", "octo", in); err != nil {
			t.Fatal(err)
		}
	}
	for name, sources := range map[string][]string{"unset": nil, "github only": {config.SourceGitHub}, "none": {}} {
		r.Config.Tasks.Sources = sources
		r.Invalidate("acme/app")
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, tk := range q.Tasks {
			refs = append(refs, tk.Ref)
		}
		if !reflect.DeepEqual(refs, []string{RepoFilesRef}) {
			t.Errorf("sources %s: tasks %v, want only %s", name, refs, RepoFilesRef)
		}
	}
	// With the list on, both are handed out.
	r.Config.Tasks.Sources = []string{config.SourceBuiltin}
	r.Invalidate("acme/app")
	if q, _ := r.Queue(ctx, "acme/app"); len(q.Tasks) != 2 {
		t.Errorf("builtin on: %d tasks, want 2", len(q.Tasks))
	}
	// Its merge ends it, with the list off.
	r.Config.Tasks.Sources = nil
	r.Invalidate("acme/app")
	if _, err := r.EndMerged(ctx, "acme/app", []string{RepoFilesRef, "OTHER-1"}); err != nil {
		t.Fatal(err)
	}
	if m.tasks[m.key("acme/app", RepoFilesRef)].State != store.OwnTaskDone {
		t.Error("the merged files task isn't done")
	}
	if m.tasks[m.key("acme/app", "OTHER-1")].State != store.OwnTaskOpen {
		t.Error("a person's task was ended with the list off")
	}
}

// The state of the files task is read from the list: open, closed without
// merging (shows Make again, the next press uses the next ref), or done.
func TestRepoFilesState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	put := func(ref string) {
		t.Helper()
		if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: ref, Title: "t", Paths: []string{"AGENTS.md"}}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() RepoFilesState {
		t.Helper()
		st, err := b.RepoFilesState(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := state(); st.Open || st.Closed || st.Next != "repo-files" {
		t.Fatalf("none yet: %+v", st)
	}
	put("repo-files")
	put("repo-files") // a second press: still the one task
	if st := state(); !st.Open || st.Ref != "repo-files" || len(m.tasks) != 1 {
		t.Fatalf("open: %+v (%d tasks)", st, len(m.tasks))
	}
	if err := b.Closed(ctx, "acme/app", "repo-files"); err != nil {
		t.Fatal(err)
	}
	if st := state(); st.Open || !st.Closed || st.Next != "repo-files-2" {
		t.Fatalf("closed unmerged: %+v", st)
	}
	put("repo-files-2")
	if err := b.Done(ctx, "acme/app", "repo-files-2"); err != nil {
		t.Fatal(err)
	}
	if st := state(); st.Open || st.Closed || st.Next != "repo-files-3" {
		t.Fatalf("merged: %+v", st)
	}
	for ref, want := range map[string]bool{"repo-files": true, "repo-files-12": true, "repo-files-": false, "repo-files-x": false, "my-repo-files": false, "repo-filesx": false} {
		if IsRepoFilesRef(ref) != want {
			t.Errorf("IsRepoFilesRef(%q) = %v", ref, !want)
		}
	}
}

// The task that adds missing repository files is standard (its own paths,
// such as .github/workflows, would make it strong) and sorts after other new
// work.
func TestRepoFilesTaskIsStandardAndLate(t *testing.T) {
	t.Parallel()
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	ctx := context.Background()
	if _, err := b.Put(ctx, "acme/app", "x", TaskInput{Ref: RepoFilesRef, Title: "Add missing repository files: AGENTS.md", Paths: []string{"AGENTS.md"}}); err != nil {
		t.Fatal(err)
	}
	tasks, err := b.Tasks(ctx, "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, %v", tasks, err)
	}
	if tasks[0].Tier != TierStandard || !tasks[0].late {
		t.Fatalf("task %+v: want standard and late", tasks[0])
	}
}

// The fields of the one task format are kept, changed by an edit, and
// reach the agent as the task's text (Form); a task sent without them
// reads as before, with no text of its own (#624).
func TestBuiltinKeepsEveryField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	f := store.OwnTaskFields{What: "Export the list as CSV, so teams can share it.", After: []string{"ENG-1", " #12 ", "eng-1"},
		HowToCheck: "go test ./api", NotInTask: "The page that shows it.", Design: "docs/design/tasks/README.md (One task format)"}
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "EXP-1", Title: "Export", DoneWhen: "- CSV downloads\n- [ ] Docs updated",
		Paths: []string{"api/**"}, OwnTaskFields: f}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "OLD-1", Title: "As before", DoneWhen: "It works"}); err != nil {
		t.Fatal(err)
	}
	kept := m.tasks[m.key("acme/app", "EXP-1")].OwnTaskFields
	want := f
	want.After = []string{"ENG-1", "#12"} // trimmed, a ref once
	if !reflect.DeepEqual(kept, want) {
		t.Fatalf("kept %+v, want %+v", kept, want)
	}
	byRef := func() map[string]Task {
		t.Helper()
		tasks, err := b.Tasks(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Task{}
		for _, t := range tasks {
			out[t.Ref] = t
		}
		return out
	}
	tasks := byRef()
	form := tasks["EXP-1"].Form()
	if form.What != f.What || form.HowToCheck != f.HowToCheck || form.NotInTask != f.NotInTask || form.Design != f.Design ||
		!reflect.DeepEqual(form.DoneWhen, []string{"CSV downloads", "Docs updated"}) || form.Unplaced != "" {
		t.Fatalf("form = %+v", form)
	}
	if got := tasks["EXP-1"].AfterRefs(); !reflect.DeepEqual(got, want.After) {
		t.Fatalf("after = %v", got)
	}
	if old := tasks["OLD-1"]; old.CheckText != "" || len(old.AfterRefs()) != 0 || CheckTask(old).Body != "Done when: It works" {
		t.Fatalf("a task without the fields changed: %+v", old)
	}

	// An edit changes only the fields it names.
	what, none := "Export it.", []string{}
	if err := b.Edit(ctx, "acme/app", "octo", "EXP-1", TaskPatch{What: &what, After: &none}); err != nil {
		t.Fatal(err)
	}
	want.What, want.After = what, nil
	if kept := m.tasks[m.key("acme/app", "EXP-1")].OwnTaskFields; !reflect.DeepEqual(kept, want) {
		t.Fatalf("after the edit %+v, want %+v", kept, want)
	}
	if got := m.tasks[m.key("acme/app", "EXP-1")].DoneWhen; got != "- CSV downloads\n- [ ] Docs updated" {
		t.Fatalf("the edit changed done-when: %q", got)
	}
}

// A field taskform's writer refuses is refused by the list too, naming the
// field, with the writer's own answer; nothing is kept (#624).
func TestBuiltinRefusesWhatTheWriterRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ok := taskform.Task{Title: "T", What: "W.", DoneWhen: []string{"D"}}
	for name, c := range map[string]struct {
		set   func(*store.OwnTaskFields)
		form  func(*taskform.Task)
		field string
	}{
		"files in what": {func(f *store.OwnTaskFields) { f.What = "Fix it.\nPaths: web/x.go" },
			func(t *taskform.Task) { t.What = "Fix it.\nPaths: web/x.go" }, TaskFieldWhat},
		"blank line in how to check": {func(f *store.OwnTaskFields) { f.HowToCheck = "go test\n\ngo vet" },
			func(t *taskform.Task) { t.HowToCheck = "go test\n\ngo vet" }, TaskFieldHowToCheck},
		"after line in not in this task": {func(f *store.OwnTaskFields) { f.NotInTask = "After: #3" },
			func(t *taskform.Task) { t.NotInTask = "After: #3" }, TaskFieldNotInTask},
		"design on two lines": {func(f *store.OwnTaskFields) { f.Design = "a.md\nb.md" },
			func(t *taskform.Task) { t.Design = "a.md\nb.md" }, TaskFieldDesign},
		"a ref it can't read": {func(f *store.OwnTaskFields) { f.After = []string{"the login task"} },
			func(t *taskform.Task) { t.After = []string{"the login task"} }, TaskFieldAfter},
	} {
		in := TaskInput{Ref: "A-1", Title: "Do it"}
		c.set(&in.OwnTaskFields)
		probe := ok
		c.form(&probe)
		_, werr := taskform.Write(probe)
		var fe *taskform.Error
		if !errors.As(werr, &fe) {
			t.Fatalf("%s: the writer takes it (%v)", name, werr)
		}
		m := &memTasks{}
		b, _, _ := newBuiltin(m)
		_, err := b.Put(ctx, "acme/app", "octo", in)
		var te *TaskError
		if !errors.As(err, &te) || te.Code != TaskInvalid || te.Field != c.field || te.Message != fe.Error() {
			t.Errorf("%s: %+v, want %s refused with %q", name, te, c.field, fe.Error())
		}
		if len(m.tasks) != 0 {
			t.Errorf("%s: a refused task was kept", name)
		}
	}
	// Past the length limit, and through an edit too.
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "A-1", Title: "Do it"}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("w", BuiltinFieldMax+1)
	var te *TaskError
	if err := b.Edit(ctx, "acme/app", "octo", "A-1", TaskPatch{What: &long}); !errors.As(err, &te) || te.Field != TaskFieldWhat {
		t.Fatalf("long what: %v", err)
	}
	bad := "Paths: x.go"
	if err := b.Edit(ctx, "acme/app", "octo", "A-1", TaskPatch{HowToCheck: &bad}); !errors.As(err, &te) || te.Field != TaskFieldHowToCheck {
		t.Fatalf("edit with a Paths line: %v", err)
	}
	if got := m.tasks[m.key("acme/app", "A-1")].OwnTaskFields; !reflect.DeepEqual(got, store.OwnTaskFields{}) {
		t.Fatalf("a refused edit changed the task: %+v", got)
	}
}

// A task on the list waits for the refs in its after: it isn't handed out
// while one is open, and says which (#624).
func TestBuiltinTaskWaitsForItsAfter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	m := &memTasks{}
	b, _, _ := newBuiltin(m)
	b.Invalidate = r.Invalidate
	r.TaskSources = []TaskSource{b}
	b.Others = r.TaskSources
	r.Config.Tasks.Sources = []string{config.SourceBuiltin}
	for _, in := range []TaskInput{
		{Ref: "SECOND-1", Title: "Second", Paths: []string{"b/**"}, CreatedAt: builtinT0.Add(-2 * time.Hour),
			OwnTaskFields: store.OwnTaskFields{After: []string{"FIRST-1"}}},
		{Ref: "FIRST-1", Title: "First", Paths: []string{"a/**"}, CreatedAt: builtinT0.Add(-time.Hour)},
	} {
		if _, err := b.Put(ctx, "acme/app", "octo", in); err != nil {
			t.Fatal(err)
		}
	}
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != "FIRST-1" {
		t.Fatalf("next: %+v %v, want FIRST-1 (SECOND-1 waits)", res, err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "SECOND-1" || res.Skipped[0].Kind != SkipAfter || !slices.Equal(res.Skipped[0].Blockers, []string{"FIRST-1"}) {
		t.Fatalf("skipped %+v, want SECOND-1 waiting for FIRST-1", res.Skipped)
	}
}

func (m *memTasks) NoteOwnTask(_ context.Context, repo, ref, by, note string, reopen bool, now time.Time) (store.OwnTask, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[m.key(repo, ref)]
	if !ok || reopen && t.State == store.OwnTaskOpen {
		return t, false, nil
	}
	t.DoneWhen, t.Changed = note+"\n\n"+t.DoneWhen, now
	if reopen {
		t.State, t.By, t.DoneAt = store.OwnTaskOpen, by, time.Time{}
	}
	m.tasks[m.key(repo, ref)] = t
	return t, true, nil
}

// A line of Mergepace's own goes on a task open or done, and Reopen hands a
// done one out again; each change is seen at once and recorded.
func TestBuiltinNoteAndReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, inv, log := newBuiltin(&memTasks{})
	if _, err := b.Put(ctx, "acme/app", "octo", TaskInput{Ref: "ABC-1", Title: "First", DoneWhen: "it works"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Done(ctx, "acme/app", "ABC-1"); err != nil {
		t.Fatal(err)
	}
	before := len(*inv)
	if err := errors.Join(b.Note(ctx, "acme/app", "ABC-1", "Fixed."), b.Note(ctx, "acme/app", "ABC-9", "Fixed.")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := b.Task(ctx, "acme/app", "ABC-1"); err != nil || !ok || got.State != store.OwnTaskDone || !strings.HasPrefix(got.DoneWhen, "Fixed.") {
		t.Fatalf("noted: %+v %v %v", got, ok, err)
	}
	if err := b.Reopen(ctx, "acme/app", "ABC-1", "someone", "Opened again."); err != nil {
		t.Fatal(err)
	}
	if tasks, err := b.Tasks(ctx, "acme/app"); err != nil || len(tasks) != 1 {
		t.Fatalf("open after Reopen: %+v %v", tasks, err)
	}
	if n := len(*inv) - before; n != 2 {
		t.Errorf("the cached list was dropped %d times, want once for each change", n)
	}
	pending, _ := log.Pending()
	if last := pending[len(pending)-1]; last.Kind != events.TaskChanged || last.Task != "ABC-1" {
		t.Errorf("recorded %+v", last)
	}
}

// MoveAbove puts a task right above another in the order agents get them,
// whatever their priorities and ages, and CanGoAbove says what can't be
// moved past.
func TestBuiltinMoveAbove(t *testing.T) {
	t.Parallel()
	const own = config.SourceBuiltin
	turn := Turn{focus: []string{"next"}, first: []string{"#5"}}
	later, sooner := builtinT0, builtinT0.Add(-time.Hour)
	mine := Queued{Task: Task{Ref: "ENG-1", SourceName: own, Order: later}}
	for name, over := range map[string]Queued{
		"older":           {Task: Task{Ref: "ENG-2", SourceName: own, Order: sooner}},
		"higher priority": {Task: Task{Ref: "ENG-2", SourceName: own, Order: sooner, Priority: 2}},
		"urgent":          {Task: Task{Ref: "ENG-2", SourceName: own, Order: later, Priority: UrgentPriority}},
		"urgent, labeled": {Task: Task{Ref: "#9", SourceName: "github", Order: sooner, Priority: UrgentPriority}, Place: Place{Label: "next"}},
		"an issue":        {Task: Task{Ref: "#7", SourceName: "github", Order: sooner}},
		"no date known":   {Task: Task{Ref: "#7", SourceName: "github", Priority: 1}},
	} {
		m := &memTasks{}
		b, _, _ := newBuiltin(m)
		if _, err := b.Put(context.Background(), "acme/app", "octo", TaskInput{Ref: "ENG-1", Title: "Mine", Paths: []string{"web/**"}, CreatedAt: later}); err != nil {
			t.Fatal(err)
		}
		if !turn.Before(over, mine) {
			t.Fatalf("%s: it isn't above to start with", name)
		}
		if ok, why := turn.CanGoAbove(mine, over); !ok || why != "" {
			t.Errorf("%s: can't move: %q", name, why)
			continue
		}
		if err := b.MoveAbove(context.Background(), "acme/app", "octo", "ENG-1", over.Task); err != nil {
			t.Fatal(err)
		}
		got := m.tasks[m.key("acme/app", "ENG-1")]
		if !turn.Before(Queued{Task: Task{Ref: "ENG-1", SourceName: own, Order: got.Order, Priority: got.Priority}}, over) {
			t.Errorf("%s: still below after the move: %+v", name, got)
		}
		if got.Title != "Mine" || len(got.Paths) != 1 || got.By != "octo" {
			t.Errorf("%s: the move changed more: %+v", name, got)
		}
	}
	for want, over := range map[string]Queued{
		"Mergepace's own fix goes first":           {Task: Task{Ref: "mergepace:fix-main", SourceName: "mergepace"}},
		"#5 goes first: someone set it to be next": {Task: Task{Ref: "#5", SourceName: "github", Order: sooner}},
		"#6 goes first: it has the label next":     {Task: Task{Ref: "#6", SourceName: "github", Order: sooner}, Place: Place{Label: "next"}},
		"#7 goes first: it is about a flaky test":  {Task: Task{Ref: "#7", SourceName: "github", Order: sooner}, Place: Place{Quarantined: true}},
	} {
		if ok, why := turn.CanGoAbove(mine, over); ok || why != want {
			t.Errorf("over %s: %v %q, want %q", over.Ref, ok, why, want)
		}
	}
	if ok, why := turn.CanGoAbove(Queued{Task: mine.Task, Place: Place{Late: true}}, Queued{Task: Task{Ref: "ENG-2", SourceName: own, Order: sooner}}); ok || why != "it goes after all other work" {
		t.Errorf("a task that goes last: %v %q", ok, why)
	}
}

// The queue keeps what sets a task's place, which a saved copy of it would
// lose otherwise.
func TestPlaceOfKeepsWhatOrders(t *testing.T) {
	t.Parallel()
	task := Task{Ref: "#6", SourceName: "github", labels: []string{"bug", "Next"}, quarantined: true, late: true}
	p := placeOf(task, []string{"soon", "next"})
	if p != (Place{Label: "next", Quarantined: true, Late: true}) {
		t.Fatalf("place %+v", p)
	}
	back := Queued{Task: Task{Ref: "#6"}, Place: p}.task()
	if !back.late || !back.quarantined || focusRank(back, []string{"soon", "next"}) != 1 {
		t.Fatalf("read back: %+v", back)
	}
	if p := placeOf(Task{Ref: "#7", labels: []string{"bug"}}, []string{"next"}); p != (Place{}) {
		t.Fatalf("a plain task: %+v", p)
	}
}

// Every priority has its word.
func TestPriorityWord(t *testing.T) {
	t.Parallel()
	for p, want := range map[int]string{0: "Normal", 1: "Above normal", 2: "High", 3: "Urgent", -1: "Normal", 9: "Urgent"} {
		if got := PriorityWord(p); got != want {
			t.Errorf("%d: %q, want %q", p, got, want)
		}
	}
}

// A task with several mistakes is refused with all of them, in the order of
// the form.
func TestBuiltinSaysEveryMistake(t *testing.T) {
	t.Parallel()
	b, _, _ := newBuiltin(&memTasks{})
	_, err := b.Put(context.Background(), "acme/app", "octo", TaskInput{Ref: "bad id!!", Priority: 7, URL: "ftp://x.example/", Paths: []string{"../etc"}, DoneWhen: strings.Repeat("d", BuiltinDoneWhenMax+1)})
	var fields []string
	for _, te := range TaskErrors(err) {
		fields = append(fields, te.Field)
	}
	if got, want := strings.Join(fields, " "), strings.Join([]string{TaskFieldRef, TaskFieldTitle, TaskFieldDoneWhen, TaskFieldURL, TaskFieldPriority, TaskFieldPaths}, " "); got != want {
		t.Fatalf("refused %q, want %q: %v", got, want, err)
	}
	if got := TaskErrors(errors.New("database down")); got != nil {
		t.Fatalf("not about a task: %v", got)
	}
}

// A save over a version the task no longer has changes nothing; one on its
// current version is kept, and another save on the old version is refused
// once the first changed the task.
func TestBuiltinEditIfRefusesAnOldVersion(t *testing.T) {
	t.Parallel()
	m := &memTasks{}
	b := &Builtin{Store: m}
	ctx := context.Background()
	if _, err := b.Put(ctx, "acme/app", "api", TaskInput{Ref: "ENG-1", Title: "Old", DoneWhen: "Works", Paths: []string{"a/**"}}); err != nil {
		t.Fatal(err)
	}
	opened := TaskVersion(m.tasks[m.key("acme/app", "ENG-1")])
	first, second := "First", "Second"
	if err := b.EditIf(ctx, "acme/app", "one", "ENG-1", TaskPatch{Title: &first}, opened); err != nil {
		t.Fatal(err)
	}
	if err := b.EditIf(ctx, "acme/app", "two", "ENG-1", TaskPatch{Title: &second}, opened); !IsTaskChanged(err) {
		t.Fatalf("a save on the old version: %v", err)
	}
	if got := m.tasks[m.key("acme/app", "ENG-1")]; got.Title != "First" {
		t.Fatalf("the old version's save changed the task: %+v", got)
	}
	if err := b.EditIf(ctx, "acme/app", "two", "ENG-1", TaskPatch{Title: &second}, ""); !IsTaskChanged(err) {
		t.Fatalf("a save with no version: %v", err)
	}
	if err := b.EditIf(ctx, "acme/app", "two", "ENG-1", TaskPatch{Title: &second}, TaskVersion(m.tasks[m.key("acme/app", "ENG-1")])); err != nil {
		t.Fatal(err)
	}
	// Edit, which sends only the fields it changes, still keeps both.
	prio := 2
	if err := b.Edit(ctx, "acme/app", "api", "ENG-1", TaskPatch{Priority: &prio}); err != nil {
		t.Fatal(err)
	}
	if got := m.tasks[m.key("acme/app", "ENG-1")]; got.Title != "Second" || got.Priority != 2 {
		t.Fatalf("edits of different fields: %+v", got)
	}
}
