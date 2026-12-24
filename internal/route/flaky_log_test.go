package route

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// logSrc is the quarantine fake that also reads job logs, by attempt.
type logSrc struct {
	*quarantineSrc
	logs map[int64]string
	err  error
}

func (l *logSrc) JobLogTail(_ context.Context, _, _ string, id int64, _ int) ([]string, error) {
	if l.err != nil {
		return nil, l.err
	}
	return strings.Split(l.logs[id], "\n"), nil
}

// #6443: a failed job whose check output names no test gets its tests from
// its log (0, 1 or several failures); a log that can't be read leaves the
// job alone as the unit; and a name read from a log is never quarantined.
func TestNoteFlakyNamesTestsFromLog(t *testing.T) {
	t.Parallel()
	const one = "ok  pkg\n--- FAIL: TestUsageSaveKeepsWaitingStricterValues (0.01s)\n    usage_test.go:88: got x\nFAIL\n"
	const many = "--- FAIL: TestA (0s)\n    a_test.go:1: x\n--- FAIL: TestB (0s)\n    b_test.go:2: y\n"
	for _, tc := range []struct {
		name string
		log  string
		err  error
		want string
	}{
		{"no failure line", "PASS\n", nil, "0123456789ab test"},
		{"one", one, nil, "0123456789ab test :: TestUsageSaveKeepsWaitingStricterValues @@ usage_test.go"},
		{"several", many, nil, "0123456789ab test :: TestA | TestB @@ a_test.go | b_test.go"},
		{"log can't be read", one, errors.New("gone"), "0123456789ab test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, qs, q := quarantineRouter(t)
			q.list = nil
			qs.attempts["0123456789abcdef"] = []codehost.JobAttempt{at(0, 1, "test", "failure"), at(10, 2, "test", "success")}
			qs.failed[1] = []events.FailedTest{} // the check output names no test
			r.Src = &logSrc{quarantineSrc: qs, logs: map[int64]string{1: tc.log}, err: tc.err}
			readMainState(t, r)
			run := codehost.Run{SHA: "0123456789abcdef", Branch: "main", Event: "push", Result: codehost.RunPassed, Attempt: 2}
			got, err := r.NoteFlaky(context.Background(), "acme/app", run, 0)
			if err != nil || len(got) != 1 {
				t.Fatalf("events = %+v, err %v", got, err)
			}
			if got[0].Detail != tc.want {
				t.Errorf("detail = %q, want %q", got[0].Detail, tc.want)
			}
			if names := q.tests(); len(names) != 0 {
				t.Errorf("quarantined %v: a name read from a log never is", names)
			}
		})
	}
}

var _ JobLogLines = (*github.Client)(nil)
