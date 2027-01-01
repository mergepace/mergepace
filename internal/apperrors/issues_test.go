package apperrors

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

type hostIssue struct {
	title, body string
	labels      []string
	closed      time.Time
	comments    []string
}

// fakeIssueHost is the code host's issues, in memory. Its events, in order,
// let a test see that a label went before an issue opened again.
type fakeIssueHost struct {
	mu      sync.Mutex
	issues  []*hostIssue
	events  []string
	openErr error
	labErr  error
}

func (h *fakeIssueHost) FindTitledIssue(_ context.Context, owner, name, title string) (int, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.issues) - 1; i >= 0; i-- {
		if h.issues[i].title == title {
			return i + 1, h.issues[i].closed.IsZero(), nil
		}
	}
	return 0, false, nil
}

func (h *fakeIssueHost) OpenIssue(_ context.Context, _, _, title, body string, labels []string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.openErr != nil {
		return 0, h.openErr
	}
	h.issues = append(h.issues, &hostIssue{title: title, body: body, labels: labels})
	h.events = append(h.events, "open")
	return len(h.issues), nil
}

func (h *fakeIssueHost) AddComment(_ context.Context, _, _ string, n int, body string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issues[n-1].comments = append(h.issues[n-1].comments, body)
	h.events = append(h.events, "comment")
	return nil
}

func (h *fakeIssueHost) ReopenIssue(_ context.Context, _, _ string, n int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issues[n-1].closed = time.Time{}
	h.events = append(h.events, "reopen")
	return nil
}

func (h *fakeIssueHost) ClosedAt(_ context.Context, _, _ string, n int) (time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.issues[n-1].closed, nil
}

func (h *fakeIssueHost) RemoveIssueLabel(_ context.Context, _, _ string, n int, label string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.labErr != nil {
		return h.labErr
	}
	var kept []string
	for _, l := range h.issues[n-1].labels {
		if l != label {
			kept = append(kept, l)
		}
	}
	h.issues[n-1].labels = kept
	h.events = append(h.events, "unlabel")
	return nil
}

func issueTasks(h *fakeIssueHost, public func(context.Context, string) (bool, error), now *time.Time) IssueTasks {
	return IssueTasks{Host: h, Labels: h, Public: public, TaskLabel: func(string) string { return "agent-ready" },
		Now: func() time.Time { return *now }}
}

func private(context.Context, string) (bool, error) { return false, nil }

// secretReport is an error whose text and link must never reach a public
// issue.
func secretReport() Report {
	r := rep("TypeError")
	r.Fatal = true
	r.Text = "card 4242 of ann@example.com failed"
	r.URL = "https://errors.example/e/1?user=ann"
	r.Version = "v1.2.3"
	return r
}

// #578: on a public repository the issue holds names from the code only,
// whatever else is set; one whose visibility can't be read counts as
// public. A private one holds the task as the list has it.
func TestIssueOnAPublicRepositoryHoldsNamesOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		public func(context.Context, string) (bool, error)
		text   bool
	}{
		{"public", func(context.Context, string) (bool, error) { return true, nil }, false},
		{"can't be read", func(context.Context, string) (bool, error) { return false, errors.New("down") }, false},
		{"not known", nil, false},
		{"private", private, true},
	} {
		now := tasksT0
		h := &fakeIssueHost{}
		task := kindTask(secretReport(), FixBy)
		task.DoneWhen += notesText(Notes{By: "helper", ErrorNotes: recovery.ErrorNotes{Title: "A title", Cause: "a cause the helper wrote"}})
		if err := issueTasks(h, c.public, &now).PutErrorTask(context.Background(), "acme/app", task); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(h.issues) != 1 {
			t.Fatalf("%s: %d issues, want 1", c.name, len(h.issues))
		}
		body := h.issues[0].body
		for _, outside := range []string{"4242", "example.com", "errors.example", "a cause the helper wrote", "Suggested by"} {
			if strings.Contains(body, outside) != c.text {
				t.Errorf("%s: %q in the body is %v, want %v: %q", c.name, outside, !c.text, c.text, body)
			}
		}
		for _, name := range []string{"TypeError", "app/cart.js", "total", "v1.2.3", "crashed"} {
			if !strings.Contains(body, name) {
				t.Errorf("%s: the body lost the name %q: %q", c.name, name, body)
			}
		}
		if strings.Contains(h.issues[0].title, "4242") {
			t.Errorf("%s: the text reached the title: %q", c.name, h.issues[0].title)
		}
	}
}

// A task kept without its names (a saved wait) never falls back to the
// text on a public repository.
func TestPublicIssueWithoutNamesHoldsNoText(t *testing.T) {
	t.Parallel()
	task := kindTask(secretReport(), FixBy)
	task.Names = ""
	if body := issueBody(task, true, ""); strings.Contains(body, "4242") || body == "" {
		t.Fatalf("body = %q", body)
	}
}

// One issue for each kind, found again by its title; under fix it has the
// task label, under ask it waits for a person to add it.
func TestOneIssueForEachKind(t *testing.T) {
	t.Parallel()
	now := tasksT0
	h := &fakeIssueHost{}
	it := issueTasks(h, private, &now)
	ctx := context.Background()
	var made []int
	it.Made = func(_ context.Context, _ string, n int) error { made = append(made, n); return nil }
	fix, ask := kindTask(rep("TypeError"), FixBy), kindTask(rep("RangeError"), AskBy)
	for range 2 {
		for _, task := range []Task{fix, ask} {
			if err := it.PutErrorTask(ctx, "acme/app", task); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(h.issues) != 2 {
		t.Fatalf("%d issues, want one for each kind", len(h.issues))
	}
	if len(made) != 4 || made[0] != 1 || made[1] != 2 {
		t.Errorf("told of %v, want each issue each time", made)
	}
	it.Made = func(context.Context, string, int) error { return errors.New("down") }
	if err := it.PutErrorTask(ctx, "acme/app", fix); err == nil {
		t.Error("an issue whose number wasn't saved counts as written")
	}
	if got := strings.Join(h.issues[0].labels, ","); got != "agent-ready" {
		t.Errorf("fix: labels %q, want the task label", got)
	}
	if len(h.issues[1].labels) != 0 || !strings.Contains(h.issues[1].body, "add the label `agent-ready`") {
		t.Errorf("ask: labels %q, body %q: want no label, and the step to add it", h.issues[1].labels, h.issues[1].body)
	}
	if len(h.issues[0].comments)+len(h.issues[1].comments) != 0 {
		t.Error("an open issue was written to again")
	}
}

// A closed issue opens again once it closed NoVersionAfter ago, with one
// comment, and without the task label, which goes first: Mergepace can't
// tell how many fixes it had, so no agent starts on it. Sooner it stays
// closed, and so does one whose label can't be taken off.
func TestClosedIssueOpensAgainForAPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	task := kindTask(rep("TypeError"), FixBy)
	now := tasksT0
	h := &fakeIssueHost{}
	it := issueTasks(h, private, &now)
	if err := it.PutErrorTask(ctx, "acme/app", task); err != nil {
		t.Fatal(err)
	}
	h.issues[0].closed = now
	now = now.Add(NoVersionAfter - time.Minute)
	if err := it.PutErrorTask(ctx, "acme/app", task); err != nil || h.issues[0].closed.IsZero() {
		t.Fatalf("err %v: opened again %s after it closed", err, NoVersionAfter-time.Minute)
	}
	h.labErr = errors.New("may not change labels")
	now = tasksT0.Add(NoVersionAfter)
	if err := it.PutErrorTask(ctx, "acme/app", task); err == nil || h.issues[0].closed.IsZero() {
		t.Fatalf("err %v: opened again with its task label still on", err)
	}
	h.labErr = nil
	if err := it.PutErrorTask(ctx, "acme/app", task); err != nil {
		t.Fatal(err)
	}
	got := h.issues[0]
	if !got.closed.IsZero() || len(got.labels) != 0 || len(got.comments) != 1 || len(h.issues) != 1 {
		t.Fatalf("issue %+v: want it open again, no label, one comment", got)
	}
	if !strings.Contains(got.comments[0], "A person decides what to do next") {
		t.Errorf("comment %q", got.comments[0])
	}
	if ev := strings.Join(h.events, ","); ev != "open,unlabel,reopen,comment" {
		t.Errorf("events %s: the label must go before it opens again", ev)
	}
	noLabels := IssueTasks{Host: h, TaskLabel: func(string) string { return "agent-ready" }, Now: func() time.Time { return now }}
	got.closed = tasksT0
	if err := noLabels.PutErrorTask(ctx, "acme/app", task); err == nil || got.closed.IsZero() {
		t.Fatalf("err %v: opened again with no way to take its label off", err)
	}
}

// A new issue asks for room first and gives it back when it couldn't be
// opened; with no room nothing is opened. A repository that isn't
// owner/name, or no code host, writes nothing.
func TestFileIssueRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &fakeIssueHost{openErr: errors.New("down")}
	gave := 0
	room := func(context.Context) (func(), bool, error) { return func() { gave++ }, true, nil }
	if _, _, err := FileIssue(ctx, h, "acme/app", Issue{Title: "t"}, room); err == nil || gave != 1 {
		t.Fatalf("err %v, gave back %d: want the room given back", err, gave)
	}
	h.openErr = nil
	full := func(context.Context) (func(), bool, error) { return nil, false, nil }
	if _, did, err := FileIssue(ctx, h, "acme/app", Issue{Title: "t"}, full); err != nil || did != IssueNoRoom || len(h.issues) != 0 {
		t.Fatalf("did %q err %v issues %d: want no room", did, err, len(h.issues))
	}
	if _, _, err := FileIssue(ctx, h, "acme", Issue{Title: "t"}, nil); err == nil {
		t.Error("a repository without its owner was written to")
	}
	if err := (IssueTasks{}).PutErrorTask(ctx, "acme/app", kindTask(rep("E"), FixBy)); err == nil {
		t.Error("no code host, and no error")
	}
	// Many errors at once are a new event each time: a closed one stays,
	// and a new one opens.
	h.issues = []*hostIssue{{title: "t", closed: tasksT0}}
	if _, did, err := FileIssue(ctx, h, "acme/app", Issue{Title: "t"}, nil); err != nil || did != IssueOpened || len(h.issues) != 2 {
		t.Fatalf("did %q err %v: want a new issue", did, err)
	}
}

// The task's Names never hold the error's text or its link.
func TestKindTaskNamesHoldNoText(t *testing.T) {
	t.Parallel()
	task := kindTask(secretReport(), AskBy)
	if !strings.Contains(task.DoneWhen, "4242") || strings.Contains(task.Names, "4242") || strings.Contains(task.Names, "errors.example") {
		t.Fatalf("done-when %q, names %q", task.DoneWhen, task.Names)
	}
	many := togetherTask([]Report{secretReport(), rep("RangeError")}, FixBy)
	if many.Names != many.DoneWhen || strings.Contains(many.Names, "4242") {
		t.Fatalf("many at once: names %q", many.Names)
	}
}
