package codehost_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestRefusedMerge(t *testing.T) {
	t.Parallel()

	own := &codehost.MergeRefusal{Why: codehost.MergeNotReady, Status: 405, Message: "a draft"}
	for _, c := range []struct {
		err  error
		why  codehost.MergeWhy // "" for no refusal
		text string
	}{
		{nil, "", ""},
		{context.DeadlineExceeded, "", ""},
		{errors.New("502"), "", ""},
		{own, codehost.MergeNotReady, "a draft"},
		{fmt.Errorf("merging: %w", own), codehost.MergeNotReady, "a draft"},
		{&codehost.RefusedError{Message: "single sign-on"}, codehost.MergeNoPermission, "single sign-on"},
		{codehost.ErrStale, codehost.MergeOther, codehost.ErrStale.Error()},
		{fmt.Errorf("reading: %w", codehost.ErrNotFound), codehost.MergeOther, codehost.ErrNotFound.Error()},
		{codehost.ErrConflict, codehost.MergeOther, codehost.ErrConflict.Error()},
		{codehost.ErrUnsupported, codehost.MergeOther, codehost.ErrUnsupported.Error()},
	} {
		r, ok := codehost.RefusedMerge(c.err)
		if ok != (c.why != "") {
			t.Errorf("%v: refused %v", c.err, ok)
			continue
		}
		if ok && (r.Why != c.why || r.Message != c.text) {
			t.Errorf("%v: %+v, want %s %q", c.err, r, c.why, c.text)
		}
	}
	stale := &codehost.MergeRefusal{Why: codehost.MergeOther, Err: codehost.ErrStale}
	if !errors.Is(stale, codehost.ErrStale) {
		t.Error("a refusal for new commits isn't ErrStale")
	}
}
