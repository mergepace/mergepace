package web

import (
	"context"
	"html/template"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// reportAppErrors is the Report's "Errors from your app" section: how many
// were fixed and stayed quiet, the usual time from first seen to fixed, how
// many came back, and how often a task that waited for another's fix saw its
// own error stay quiet (docs/design/errors, "What a person sees", "How we'll
// know"). It is built from the saved errors only, never a read of another
// service.
type reportAppErrors struct {
	// Count is the fold's summary ("3 fixed").
	Count string
	Rows  [][2]string // each a measure and its number
	Note  string
}

// reportAppErrorsFor builds the section for the period from..to (to is the
// start of the last day), nil when nothing happened to an error in it or
// the errors can't be read.
func (s *Server) reportAppErrorsFor(ctx context.Context, repo string, from, to time.Time) *reportAppErrors {
	kinds, watches, ok := s.appErrorsRead(ctx, repo)
	if !ok {
		return nil
	}
	return reportAppErrorsOf(stats.ErrorNumbersFor(kinds, watches, from, to.AddDate(0, 0, 1)))
}

// reportAppErrorsOf says n in plain words; nil when n has nothing.
func reportAppErrorsOf(n stats.ErrorNumbers) *reportAppErrors {
	if !n.Any() {
		return nil
	}
	v := &reportAppErrors{Count: strconv.Itoa(n.Fixed) + " fixed"}
	v.Rows = append(v.Rows, [2]string{"Errors fixed and quiet since", strconv.Itoa(n.Fixed)})
	took := "not known yet"
	if n.Median > 0 {
		took = stats.Duration(n.Median)
	}
	v.Rows = append(v.Rows, [2]string{"Usual time from first seen to fixed", took})
	v.Rows = append(v.Rows, [2]string{"Came back after a fix", strconv.Itoa(n.Back)})
	if n.Waited > 0 {
		v.Rows = append(v.Rows, [2]string{"Waited for another's fix and stayed quiet", strconv.Itoa(n.Quiet) + " of " + strconv.Itoa(n.Waited)})
		v.Note = "A task waits for another's fix when the helper thinks they share a cause. If most of those errors do not stay quiet, waiting does not help."
	}
	return v
}

// Table is the numbers.
func (v *reportAppErrors) Table() *uiTable {
	t := &uiTable{Label: "Errors from your app", RowHead: true, Head: []string{"What", "Number"}}
	for _, r := range v.Rows {
		t.Rows = append(t.Rows, []template.HTML{cellText(r[0]), cellText(r[1])})
	}
	return t
}
