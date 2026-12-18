package cigate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

type fakeHead struct {
	head    string
	err     error
	runs    int
	runsErr error
}

func (f fakeHead) BranchHead(context.Context, string, string, string) (string, error) {
	return f.head, f.err
}

func (f fakeHead) RunsForCommit(context.Context, string, string, int64, string) (int, error) {
	return f.runs, f.runsErr
}

// TestDecide runs in a synctest bubble: the 2-minute settle passes on fake
// time, and each decision is made exactly 2 minutes after it was asked for.
func TestDecide(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testDecide)
}

func testDecide(t *testing.T) {
	in := Input{Repo: "acme/app", Branch: "claude/x", SHA: "aaaaaaa1", Settle: 2 * time.Minute, WorkflowID: 42}
	cases := []struct {
		name string
		src  fakeHead
		run  bool
	}{
		{"still newest", fakeHead{head: "AAAAAAA1"}, true},
		{"superseded", fakeHead{head: "bbbbbbb2", runs: 1}, false},
		{"newer commit has no run ([skip ci])", fakeHead{head: "bbbbbbb2"}, true},
		{"can't check the newer commit's runs", fakeHead{head: "bbbbbbb2", runsErr: errors.New("timeout")}, true},
		{"fork or deleted branch", fakeHead{err: fmt.Errorf("%w: branch gone", codehost.ErrNotFound)}, true},
		{"API trouble", fakeHead{err: errors.New("timeout")}, true},
	}
	for _, c := range cases {
		start := time.Now()
		d, err := Decide(context.Background(), c.src, in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if d.Run != c.run || d.Reason == "" {
			t.Errorf("%s: got run=%v (%s), want %v", c.name, d.Run, d.Reason, c.run)
		}
		if slept := time.Since(start); slept != 2*time.Minute {
			t.Errorf("%s: settled for %v, want 2m", c.name, slept)
		}
	}
	if _, err := Decide(context.Background(), fakeHead{}, Input{Repo: "acme/app"}); err == nil {
		t.Error("missing branch and SHA should be an error")
	}
}

func TestDecideOutsideActionsTrustsTheNewerCommit(t *testing.T) {
	t.Parallel()
	// No workflow ID (another CI system): a newer head is enough.
	d, err := Decide(context.Background(), fakeHead{head: "bbbbbbb2"}, Input{Repo: "acme/app", Branch: "x", SHA: "aaaaaaa1"})
	if err != nil || d.Run {
		t.Fatalf("got %+v %v, want skip", d, err)
	}
}

func TestDecideReasonForUnreadableBranch(t *testing.T) {
	t.Parallel()
	in := Input{Repo: "acme/app", Branch: "claude/x", SHA: "aaaaaaa1"}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"wrapped not found", fmt.Errorf("reading the branch: %w", codehost.ErrNotFound), "Can't see branch claude/x here (a fork?)"},
		{"other error", errors.New("timeout"), "Couldn't read the branch, so running as usual: timeout"},
	} {
		d, err := Decide(context.Background(), fakeHead{err: c.err}, in)
		if err != nil || !d.Run || !strings.Contains(d.Reason, c.want) {
			t.Errorf("%s: got %+v %v, want run with %q", c.name, d, err, c.want)
		}
	}
}
