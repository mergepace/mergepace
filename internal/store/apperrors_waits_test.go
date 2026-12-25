package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// A task's wait is kept whole, ends once on whichever copy ends it first,
// and is one per task.
func TestErrorWaits(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	w := apperrors.Wait{Ref: "err-aaaaaaaaaaaa", For: "err-bbbbbbbbbbbb", Since: t0,
		Task: apperrors.Task{Ref: "err-aaaaaaaaaaaa", By: apperrors.FixBy, Title: "Fix it", DoneWhen: "- [ ] it stops", Names: "names only", Priority: 2}}
	for range 2 {
		if err := db.SaveErrorWait(ctx, "Acme/App", w); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.ErrorWaits(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].Ref != w.Ref || got[0].For != w.For || !got[0].Since.Equal(t0) || got[0].Task != w.Task {
		t.Fatalf("waits %+v, %v, want %+v", got, err, w)
	}
	if repos, err := db.ErrorWatchRepos(ctx); err != nil || strings.Join(repos, ",") != "acme/app" {
		t.Fatalf("repositories to look at: %q %v", repos, err)
	}
	for i, want := range []bool{true, false} {
		if ended, err := db.EndErrorWait(ctx, "acme/app", w.Ref); err != nil || ended != want {
			t.Fatalf("end %d: %v %v, want %v", i, ended, err, want)
		}
	}
	if err := db.SaveErrorWait(ctx, "acme/app", apperrors.Wait{Ref: "err-x"}); err == nil {
		t.Fatal("a wait for nothing was saved")
	}
}

// The issues made from errors are known again, by number, in their own
// repository only.
func TestErrorIssues(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for range 2 {
		if err := db.SaveErrorIssue(ctx, "Acme/App", 12, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		repo    string
		numbers []int
		want    bool
	}{
		"it":               {"acme/app", []int{12}, true},
		"among others":     {"acme/app", []int{3, 12}, true},
		"another":          {"acme/app", []int{3}, false},
		"none":             {"acme/app", nil, false},
		"other repository": {"acme/other", []int{12}, false},
	} {
		if got, err := db.AnyErrorIssue(ctx, c.repo, c.numbers); err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, c.want)
		}
	}
}

// NoteOwnTask puts a line on top of a task, open or done, and opens a done
// one again when asked; it never makes one.
func TestNoteOwnTask(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	put := OwnTask{Repo: "acme/app", Ref: "err-1", Title: "Fix it", DoneWhen: "it stops", Order: t0, By: "error"}
	if _, err := db.PutOwnTask(ctx, put, OwnTaskPut{}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "err-1", "builtin", t0); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.NoteOwnTask(ctx, "Acme/App", "err-1", "", "Fixed.", false, t0)
	if err != nil || !ok || got.State != OwnTaskDone || got.DoneWhen != "Fixed.\n\nit stops" || got.By != "builtin" {
		t.Fatalf("noted: %+v %v %v", got, ok, err)
	}
	got, ok, err = db.NoteOwnTask(ctx, "acme/app", "err-1", "error-ask", strings.Repeat("é", OwnTaskDoneWhenMax), true, t0.Add(time.Hour))
	if err != nil || !ok || got.State != OwnTaskOpen || !got.DoneAt.IsZero() || got.By != "error-ask" || !got.Order.Equal(t0) {
		t.Fatalf("opened again: state %s, by %s, done %v, %v %v", got.State, got.By, got.DoneAt, ok, err)
	}
	if n := len([]rune(got.DoneWhen)); n != OwnTaskDoneWhenMax {
		t.Errorf("text is %d characters, want it cut to %d", n, OwnTaskDoneWhenMax)
	}
	if _, ok, err := db.NoteOwnTask(ctx, "acme/app", "err-2", "x", "note", true, t0); err != nil || ok {
		t.Fatalf("a task that isn't there: %v %v", ok, err)
	}
}

// Removing a waiting task ends its wait with it, so the copy of its text
// goes and it isn't handed out again later. Another task's wait, and
// another repository's, stay; so does the wait of a task that can't be
// removed.
func TestRemovedTaskEndsItsWait(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, at := range []struct{ repo, ref string }{{"acme/app", "err-1"}, {"acme/app", "err-2"}, {"acme/other", "err-1"}} {
		if _, err := db.PutOwnTask(ctx, OwnTask{Repo: at.repo, Ref: at.ref, Title: "Fix it", DoneWhen: "it stops", Order: t0, By: "error"}, OwnTaskPut{}, t0); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveErrorWait(ctx, at.repo, apperrors.Wait{Ref: at.ref, For: "err-9", Since: t0, Task: apperrors.Task{Ref: at.ref, DoneWhen: "the error's text"}}); err != nil {
			t.Fatal(err)
		}
	}
	waiting := func(repo, want string) {
		t.Helper()
		waits, err := db.ErrorWaits(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, w := range waits {
			refs = append(refs, w.Ref)
		}
		if got := strings.Join(refs, ","); got != want {
			t.Errorf("%s: %q waits, want %q", repo, got, want)
		}
	}
	if _, err := db.RemoveOwnTask(ctx, "Acme/App", "err-1", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	waiting("acme/app", "err-2")
	waiting("acme/other", "err-1")
	if _, _, err := db.DoneOwnTask(ctx, "acme/app", "err-2", "builtin", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RemoveOwnTask(ctx, "acme/app", "err-2", t0.Add(2*time.Hour)); !errors.Is(err, ErrOwnTaskIsDone) {
		t.Fatalf("removing a done task: %v", err)
	}
	waiting("acme/app", "err-2")
}
