package codehost_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// cancelHost is the fake host with run cancelling: it records each ask.
type cancelHost struct {
	*codehosttest.Fake
	asked []string
}

func (h *cancelHost) CancelRuns(_ context.Context, repoID, branch, sha string) (int, error) {
	h.asked = append(h.asked, repoID+" "+branch+" "+sha)
	return 1, nil
}

// A host without the optional cancel stops nothing; one with it is asked
// for exactly the branch and commit given, and never with one left empty.
func TestCancelRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if n, err := codehost.CancelRuns(ctx, codehosttest.NewFake(), "r1", "b", "s"); n != 0 || !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("a host without cancel: %d, %v; want ErrUnsupported", n, err)
	}
	if n, err := codehost.CancelRuns(ctx, nil, "r1", "b", "s"); n != 0 || !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("no host: %d, %v; want ErrUnsupported", n, err)
	}
	h := &cancelHost{Fake: codehosttest.NewFake()}
	for _, bad := range [][3]string{{"", "b", "s"}, {"r1", "", "s"}, {"r1", "b", ""}} {
		if _, err := codehost.CancelRuns(ctx, h, bad[0], bad[1], bad[2]); !errors.Is(err, codehost.ErrUnsupported) {
			t.Errorf("CancelRuns(%q) = %v; want ErrUnsupported", bad, err)
		}
	}
	if n, err := codehost.CancelRuns(ctx, h, "r1", "mergepace/train/3", "abc"); n != 1 || err != nil {
		t.Fatalf("CancelRuns = %d, %v", n, err)
	}
	if len(h.asked) != 1 || h.asked[0] != "r1 mergepace/train/3 abc" {
		t.Errorf("asked %q", h.asked)
	}
}
