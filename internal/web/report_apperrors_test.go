package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// #575: the Report counts errors fixed, the usual time to fix and how many
// came back, and says nothing when no error did anything in the period.
func TestReportAppErrorsFor(t *testing.T) {
	t.Parallel()
	kind, ref := errorKindFor("x")
	since := errPageNow.Add(-time.Hour)
	app := &Server{TaskHooks: fakeErrorStore{kinds: []store.AppErrorKind{kind}, watches: []apperrors.Watch{
		{Ref: ref, Kinds: []string{ref}, State: apperrors.Fixed, Since: since, Fixes: 2},
		{Ref: "err-w", WaitsFor: ref, State: apperrors.Released, Since: since},
	}}}
	from := errPageNow.AddDate(0, 0, -6).Truncate(24 * time.Hour)
	v := reportAppErrorsFor(context.Background(), app.TaskHooks, nil, "acme/app", from, errPageNow.Truncate(24*time.Hour))
	if v == nil || v.Count != "1 fixed" {
		t.Fatalf("section %+v", v)
	}
	var all string
	for _, r := range v.Rows {
		all += r[0] + "=" + r[1] + ";"
	}
	for _, want := range []string{"Errors fixed and quiet since=1", "first seen to fixed=2 days", "Came back after a fix=1", "stayed quiet=0 of 1"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q lacks %q", all, want)
		}
	}
	if len(v.Table().Rows) != len(v.Rows) {
		t.Error("the table lacks rows")
	}
	if reportAppErrorsFor(context.Background(), app.TaskHooks, nil, "acme/app", from.AddDate(0, 0, -60), from.AddDate(0, 0, -30)) != nil {
		t.Error("an old period shows a section")
	}
	if reportAppErrorsOf(stats.ErrorNumbers{}) != nil {
		t.Error("nothing to say shows a section")
	}
	if reportAppErrorsFor(context.Background(), nil, nil, "acme/app", from, from) != nil {
		t.Error("without a store the section shows")
	}
}
