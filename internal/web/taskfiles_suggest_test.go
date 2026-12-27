package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/route"

	"github.com/mergepace/mergepace/internal/recovery"
)

func taskFilesFacts(task int) recovery.TaskFilesFacts {
	return recovery.TaskFilesFacts{Task: task, Labels: []string{"now"}, Named: []string{"internal/web/page.go"},
		Together: [][]string{{"internal/web/page.go", "internal/web/page_test.go"}}}
}

func taskFilesExist(p string) bool {
	return p == "internal/web/page.go" || p == "internal/web/page_test.go"
}

// A task gets one suggestion from the helper: the case holds the facts
// and no text of the task, paths that are not in the repository are
// dropped, and a second ask spends no second check.
func TestTaskFilesMadeOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: "- internal/web/page_test.go\ninternal/made_up.go\ninternal/web/page.go"}
	s, db := approverServer(t, &now, asker, string(recovery.HelperHosted))
	ctx := context.Background()

	if _, ok := s.TaskFilesKept("acme/app", taskFilesFacts(5)); ok {
		t.Fatal("a suggestion was kept before one was made")
	}
	sug, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist)
	if !ok || sug.Label() != "Suggested by the test model" || strings.Join(sug.Files, "|") != "internal/web/page_test.go|internal/web/page.go" {
		t.Fatalf("suggestion %+v %v", sug, ok)
	}
	if len(asker.asked) != 1 || !strings.Contains(asker.asked[0], "Task #5") || !strings.Contains(asker.asked[0], recovery.TaskFilesInstructions) {
		t.Fatalf("asked %q", asker.asked)
	}
	_, ok = s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist)
	kept, keptOK := s.TaskFilesKept("ACME/app", taskFilesFacts(5))
	if !ok || !keptOK || len(kept.Files) != 2 || len(asker.asked) != 1 || len(db.counts) != 1 {
		t.Fatalf("second make asked %d times, counted %v", len(asker.asked), db.counts)
	}
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(6), taskFilesExist); !ok || len(asker.asked) != 2 {
		t.Fatalf("other task: asked %d times", len(asker.asked))
	}
}

// With rules only nothing is asked; a failing helper is retried after the
// wait; an answer with no existing path is never asked for again.
func TestTaskFilesNothingShownWhenNotAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	rules := &fakeAsker{answer: "internal/web/page.go"}
	s, _ := approverServer(t, &now, rules, string(recovery.HelperRules))
	s.Recovery.Hosted = rules
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); ok || len(rules.asked) != 0 {
		t.Fatalf("rules only asked %d times", len(rules.asked))
	}

	bad := &fakeAsker{err: errors.New("down")}
	s, _ = approverServer(t, &now, bad, string(recovery.HelperHosted))
	s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist)
	s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist)
	if len(bad.asked) != 1 {
		t.Fatalf("asked %d times inside the retry wait", len(bad.asked))
	}
	now = now.Add(taskFilesRetryAfter + time.Second)
	bad.err, bad.answer = nil, "internal/web/page.go"
	if sug, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); !ok || len(sug.Files) != 1 {
		t.Fatalf("after the wait: %+v %v", sug, ok)
	}

	none := &fakeAsker{answer: "internal/made_up.go"}
	s, _ = approverServer(t, &now, none, string(recovery.HelperHosted))
	for range 2 {
		if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); ok {
			t.Fatal("a made-up path was shown")
		}
	}
	if len(none.asked) != 1 {
		t.Fatalf("asked %d times for an answer with no usable path", len(none.asked))
	}
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(9), nil); ok {
		t.Fatal("with no way to check paths nothing is made")
	}
}

// The month's checks bound it.
func TestTaskFilesCountsAgainstTheMonth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: "internal/web/page.go", perMonth: 1}
	s, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	ctx := context.Background()
	s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(1), taskFilesExist)
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(2), taskFilesExist); ok || len(asker.asked) != 1 {
		t.Fatalf("asked %d times past the month's checks", len(asker.asked))
	}
}

// The suggestion is saved: a second server copy (empty memory, same
// database) shows it and asks nothing, and it is kept as waiting.
func TestTaskFilesSavedAndReadBack(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: "internal/web/page.go"}
	s, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	ctx := context.Background()
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); !ok {
		t.Fatal("nothing made")
	}
	rows, _ := s.Recovery.Uses.Waiting(ctx, "acme/app", helperuse.TaskFiles)
	if len(rows) != 1 || rows[0].Change.Target != "#5" || rows[0].State != helperuse.StateWaiting {
		t.Fatalf("saved %+v", rows)
	}

	other, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	other.Recovery.Uses = s.Recovery.Uses
	sug, ok := other.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist)
	if !ok || len(sug.Files) != 1 || sug.Label() != "Suggested by the test model" || len(asker.asked) != 1 {
		t.Fatalf("copy two: %+v %v, asked %d times", sug, ok, len(asker.asked))
	}
}

// Off, or a switch that can't be read, or nowhere to save: nothing asked.
func TestTaskFilesSwitchOffAsksNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	for name, cfgFor := range map[string]func(string) (config.Config, error){
		"off": func(string) (config.Config, error) {
			return config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}, HelperUses: config.HelperUses{TaskFiles: config.HelperUseOff}}, nil
		},
		"unreadable": func(string) (config.Config, error) {
			return config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}, HelperUses: config.HelperUses{TaskFiles: "maybe"}}, nil
		},
	} {
		asker := &fakeAsker{answer: "internal/web/page.go"}
		s, db := approverServer(t, &now, asker, string(recovery.HelperHosted))
		s.Router = &route.Router{ConfigFor: cfgFor}
		if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); ok || len(asker.asked) != 0 || len(db.counts) != 0 {
			t.Fatalf("%s: asked %d times", name, len(asker.asked))
		}
	}
	asker := &fakeAsker{answer: "internal/web/page.go"}
	s, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	s.Recovery.Uses = helperuse.Keeper{}
	if _, ok := s.MakeTaskFiles(ctx, "acme/app", taskFilesFacts(5), taskFilesExist); ok || len(asker.asked) != 0 {
		t.Fatal("asked with nowhere to keep the answer")
	}
}
