package message

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/taskform"
)

func TestTaskIssueLayout(t *testing.T) {
	t.Parallel()
	r, err := TaskIssue(
		Message{Why: "`TestLogin` failed and then passed", Next: "find why and fix that", Detail: []string{"Commit: `abc`."}},
		"[See the run that passed](https://ci.example/1)",
		taskform.Task{Title: "Flaky test: TestLogin", DoneWhen: []string{"It passes 50 times in a row."}, Paths: []taskform.Path{{Name: "internal/web/login_test.go"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := "`TestLogin` failed and then passed.\n\n[See the run that passed](https://ci.example/1)\n\n**Next:** find why and fix that.\n\nDone when:\n- [ ] It passes 50 times in a row.\n\nPaths: internal/web/login_test.go\n\n<details><summary>For engineers</summary>\n\nCommit: `abc`.\n\n</details>\n\n<sub>Opened by Mergepace</sub>"
	if r.Body != want {
		t.Fatalf("body:\n%s\nwant:\n%s", r.Body, want)
	}
	if r.Title != "Flaky test: TestLogin" {
		t.Fatalf("title %q", r.Title)
	}
	got := taskform.Read(r.Body)
	if len(got.DoneWhen) != 1 || got.PathNames()[0] != "internal/web/login_test.go" {
		t.Fatalf("read back: %+v", got)
	}
	if !strings.HasSuffix(r.Body, "</sub>") {
		t.Fatal("the small line is not last")
	}
}

func TestTaskIssueRefusesWhatReadsAsALabel(t *testing.T) {
	t.Parallel()
	if _, err := TaskIssue(Message{Why: "x", Next: "y"}, "", taskform.Task{Title: "T", DoneWhen: []string{"Paths: /etc"}}); err == nil {
		t.Fatal("a Done when line that reads as Paths was accepted")
	}
	if _, err := TaskIssue(Message{Why: "x"}, "", taskform.Task{Title: "T"}); err == nil {
		t.Fatal("a task with no Done when was accepted")
	}
}
