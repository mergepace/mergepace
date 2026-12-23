package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// openedByApp is a git host whose one open issue Mergepace's App opened and
// labelled, as the host answers for it: only octo has write access.
type openedByApp struct {
	route.Source
	is github.Issue
}

func openedIssue(n int, body string) openedByApp {
	is := github.Issue{Number: n, Title: "New", Body: body, AuthorAssociation: "CONTRIBUTOR"}
	is.User.Login = "mp[bot]"
	return openedByApp{is: is}
}

func (h openedByApp) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return []github.Issue{h.is}, nil
}

func (h openedByApp) LabelAdders(context.Context, string, string, int) (map[string][]string, error) {
	return map[string][]string{"agent-ready": {"mp[bot]"}}, nil
}

func (h openedByApp) Permission(_ context.Context, _, _, login string) (string, int64, error) {
	if login == "octo" {
		return "write", 7, nil
	}
	return "none", 0, nil
}

// handedOut says whether issue n, opened by the App with body, is a task
// with what texts keeps.
func handedOut(t *testing.T, texts route.TaskTextStore, n int, body string) bool {
	t.Helper()
	tasks, err := route.GitHubIssues{Src: openedIssue(n, body), Writers: &route.WriterCache{}, Approvals: texts,
		Label: func(string) string { return "agent-ready" }}.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return len(tasks) == 1
}

// #616: the tasks Apply split opens are handed out, as approved by the
// admin who pressed it. One whose text somebody changed since is not.
func TestApplySplitTasksAreHandedOut(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	texts := &acceptTexts{rows: map[string]route.TaskText{}}
	f.app.Router.TaskTexts = texts
	p := f.proposeSplit(t)
	if _, out := f.press(applyPath(p.ID), nil); !strings.Contains(out, "Split #50 into #60 and #61") {
		t.Fatalf("apply split:\n%s", out)
	}
	for i, w := range f.host.written()[:2] {
		var in struct{ Body string }
		if err := json.Unmarshal([]byte(w[strings.Index(w, "{"):]), &in); err != nil {
			t.Fatal(err)
		}
		if !handedOut(t, texts, 60+i, in.Body) {
			t.Errorf("#%d is not a task", 60+i)
		}
		if handedOut(t, texts, 60+i, in.Body+"\nPaths: .github/**") {
			t.Errorf("#%d is a task after its text changed", 60+i)
		}
	}
}

// failTexts can't save an approval.
type failTexts struct{ *acceptTexts }

func (failTexts) ApproveTaskText(context.Context, string, string, string, string, time.Time, time.Time) error {
	return errors.New("down")
}

// #616: an approval that can't be saved leaves the split waiting, says so,
// and closes nothing. Pressing again uses the same issue.
func TestApplySplitApprovalNotSaved(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	texts := &acceptTexts{rows: map[string]route.TaskText{}}
	f.app.Router.TaskTexts = failTexts{texts}
	p := f.proposeSplit(t)
	if _, out := f.press(applyPath(p.ID), nil); !strings.Contains(out, "Opened #60, but Mergepace couldn't save that you approved it") {
		t.Fatalf("not saved:\n%s", out)
	}
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew || len(f.host.written()) != 1 {
		t.Fatalf("split %s, wrote %q", st, f.host.written())
	}
	f.app.Router.TaskTexts = texts
	if _, out := f.press(applyPath(p.ID), nil); !strings.Contains(out, "Split #50 into #60 and #61") {
		t.Fatalf("pressed again:\n%s", out)
	}
	if !handedOut(t, texts, 60, "Paths: a.go") {
		t.Error("#60 is not a task after the second press")
	}
}
