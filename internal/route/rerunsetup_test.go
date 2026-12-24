package route

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestSetupFailedRun(t *testing.T) {
	t.Parallel()
	ok := codehost.Run{ID: "1", SHA: "abc", Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1}
	if !SetupFailedRun(ok) {
		t.Fatal("first-attempt failure should be a candidate")
	}
	for name, mod := range map[string]func(*codehost.Run){
		"second attempt": func(r *codehost.Run) { r.Attempt = 2 },
		"success":        func(r *codehost.Run) { r.Result, r.Failure = codehost.RunPassed, "" },
		"cancelled":      func(r *codehost.Run) { r.Result, r.Failure = codehost.RunCancelled, "" },
		"no sha":         func(r *codehost.Run) { r.SHA = "" },
		"no id":          func(r *codehost.Run) { r.ID = "" },
	} {
		r := ok
		mod(&r)
		if SetupFailedRun(r) {
			t.Errorf("%s: must not be a candidate", name)
		}
	}
}

// Without the setup read, or on a nil router, nothing is asked.
func TestRerunSetupPullFailsClosed(t *testing.T) {
	t.Parallel()
	run := codehost.Run{ID: "1", SHA: "abc", Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 1}
	var r *Router
	if _, asked, err := r.RerunSetupPull(context.Background(), "a/b", run, 1, nil, func(context.Context) (bool, error) { return true, nil }, nil); asked || err != nil {
		t.Fatalf("nil router asked=%v err=%v", asked, err)
	}
	r = &Router{}
	if _, asked, _ := r.RerunSetupPull(context.Background(), "a/b", run, 1, nil, nil, nil); asked {
		t.Fatal("no setup read: must not ask")
	}
}
