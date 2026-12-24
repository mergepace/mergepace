package stats

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
)

var errT0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func errKind(key string, first time.Time) ErrorKind {
	return ErrorKind{Key: key, Type: "Boom", Text: "bad <a href=x>", Versions: []string{"v1", "v2"}, Seen: 7, FirstSeen: first, LastSeen: first.Add(time.Hour)}
}

// The task's page names when the error was first seen, how often, the
// version and the result after the deploy; a task that isn't from an error
// shows nothing.
func TestErrorTaskFor(t *testing.T) {
	t.Parallel()
	k := errKind("0123456789abcdef", errT0)
	ref := ErrorRef(k.Key)
	now := errT0.Add(72 * time.Hour)
	w := &apperrors.Watch{Ref: ref, Kinds: []string{ref}, State: apperrors.Fixed, Since: errT0.Add(50 * time.Hour)}
	got := ErrorTaskFor(ref, []ErrorKind{k}, w, apperrors.Shown{By: "the helper", Lines: []string{"Title: x"}, WaitsFor: "err-other"}, now)
	if got == nil {
		t.Fatal("no view")
	}
	all := ""
	for _, f := range got.Facts {
		all += f.Name + "=" + f.Value + ";"
	}
	for _, want := range []string{"First seen=3 days ago", "7 times", "v1, v2"} {
		if !strings.Contains(all, want) {
			t.Errorf("facts %q lack %q", all, want)
		}
	}
	if got.Result != "Fixed. Not seen in the 48 hours since the deploy." || got.NotesBy != "the helper" || !strings.Contains(got.Waits, "err-other") || got.Quote != k.Text {
		t.Errorf("view %+v", got)
	}
	if ErrorTaskFor("#12", []ErrorKind{k}, nil, apperrors.Shown{}, now) != nil {
		t.Error("an issue is not an error task")
	}
	if ErrorTaskFor("err-nothing", nil, nil, apperrors.Shown{}, now) != nil {
		t.Error("an unknown ref shows nothing")
	}
}

// Each state of a fix says something different, and "can't see deploys"
// never reads as fixed.
func TestErrorResultWords(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{
		apperrors.Unseen:   "can't see your deploys",
		apperrors.ToPerson: "needs you",
		apperrors.Reopened: "open again",
		apperrors.Watching: "Waiting for the deploy",
	} {
		got := errorResult(apperrors.Watch{State: state, MergedAt: errT0, Since: errT0}, errT0.Add(time.Hour))
		if !strings.Contains(got, want) || strings.HasPrefix(got, "Fixed") {
			t.Errorf("%s: %q lacks %q", state, got, want)
		}
	}
}

// The Report counts fixed errors, the usual time to fix, those that came
// back, and how often a waiting task's error stayed quiet.
func TestErrorNumbersFor(t *testing.T) {
	t.Parallel()
	kinds := []ErrorKind{errKind("aaaaaaaaaaaa1", errT0), errKind("bbbbbbbbbbbb2", errT0.Add(-24*time.Hour))}
	ra, rb := ErrorRef("aaaaaaaaaaaa1"), ErrorRef("bbbbbbbbbbbb2")
	in := errT0.Add(48 * time.Hour)
	ws := []apperrors.Watch{
		{Ref: ra, Kinds: []string{ra}, State: apperrors.Fixed, Since: in, Fixes: 1},
		{Ref: rb, Kinds: []string{rb}, State: apperrors.Fixed, Since: in.Add(time.Hour), Fixes: 2},
		{Ref: "err-c", State: apperrors.ToPerson, Since: in},
		{Ref: "err-d", WaitsFor: ra, State: apperrors.Fixed, Since: in},
		{Ref: "err-e", WaitsFor: ra, State: apperrors.Released, Since: in},
		{Ref: "err-f", State: apperrors.Fixed, Since: errT0.Add(-30 * 24 * time.Hour)}, // before the period
	}
	n := ErrorNumbersFor(kinds, ws, errT0, errT0.Add(7*24*time.Hour))
	if n.Fixed != 2 || n.Back != 2 || n.Waited != 2 || n.Quiet != 1 || !n.Any() {
		t.Fatalf("%+v", n)
	}
	if n.Median != 73*time.Hour { // 48h and 73h: the later of two
		t.Fatalf("median %v", n.Median)
	}
	if ErrorNumbersFor(kinds, nil, errT0, in).Any() {
		t.Fatal("no watches, nothing to show")
	}
}
