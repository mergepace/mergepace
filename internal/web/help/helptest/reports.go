// Package helptest holds the reports in memory, for the tests of
// internal/web/help and of the web's wiring of it: one fake, so the two
// never drift apart.
package helptest

import (
	"context"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

// Reports keeps what SaveReport is given, newest last. Set SaveErr or
// ListErr before the pages run to make sending or listing fail; read
// what was kept with Kept.
type Reports struct {
	mu      sync.Mutex
	Saved   []store.SavedReport // by case ID, 1-based
	SaveErr error
	ListErr error
	// MessageErr makes AddReportMessage fail.
	MessageErr error
}

// Kept is a copy of the reports saved so far.
func (f *Reports) Kept() []store.SavedReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.SavedReport(nil), f.Saved...)
}

// SaveReport keeps the report as the next case, waiting on the operators.
func (f *Reports) SaveReport(_ context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveErr != nil {
		return 0, f.SaveErr
	}
	if err := operator.CheckReport(happened, expected); err != nil {
		return 0, err
	}
	id := int64(len(f.Saved) + 1)
	f.Saved = append(f.Saved, store.SavedReport{ReportFacts: r, Case: id, Happened: happened, Expected: expected, Sent: now, Turn: operator.OursTurn})
	return id, nil
}

// ReportsOf is person's reports, newest first.
func (f *Reports) ReportsOf(_ context.Context, person, _ int64, _ int) ([]store.SavedReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.SavedReport
	for i := len(f.Saved) - 1; i >= 0; i-- {
		if f.Saved[i].PersonID == person {
			out = append(out, f.Saved[i])
		}
	}
	return out, f.ListErr
}

// ReportFor is person's report on case id, if it is theirs.
func (f *Reports) ReportFor(_ context.Context, person, id int64) (store.SavedReport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.Saved)) || f.Saved[id-1].PersonID != person {
		return store.SavedReport{}, false, nil
	}
	return f.Saved[id-1], true, nil
}

// AddReportMessage adds a message from the sender to their own report and
// opens it again, as store.DB does, refusing past operator.MessagesADay in
// the day with *operator.TooMany. Set MessageErr to make it fail.
func (f *Reports) AddReportMessage(_ context.Context, m store.NewReportMessage) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.MessageErr != nil {
		return 0, f.MessageErr
	}
	if err := operator.CheckMessage(m.Text); err != nil {
		return 0, err
	}
	if m.Case < 1 || m.Case > int64(len(f.Saved)) || f.Saved[m.Case-1].PersonID != m.Person {
		return 0, store.ErrNoReport
	}
	r := &f.Saved[m.Case-1]
	var sent []time.Time
	for _, old := range r.Messages {
		if !old.FromTeam {
			sent = append(sent, old.At)
		}
	}
	if again, ok := operator.SendAgain(sent, operator.MessagesADay, m.At); !ok {
		return 0, &operator.TooMany{Message: true, Again: again}
	}
	id := int64(len(r.Messages) + 1)
	r.Messages = append(r.Messages, store.ReportMessage{ID: id, By: "octo", Text: m.Text, At: m.At})
	r.Turn, r.Closed, r.ClosedWhy = operator.OursTurn, time.Time{}, ""
	return id, nil
}

// SolveReport closes person's open report, as store.DB does.
func (f *Reports) SolveReport(_ context.Context, person, id int64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.Saved)) || f.Saved[id-1].PersonID != person {
		return false, store.ErrNoReport
	}
	r := &f.Saved[id-1]
	if !r.Open() {
		return false, nil
	}
	r.Closed, r.ClosedWhy = now, operator.SolvedWhy
	return true, nil
}

// TeamAnswers adds an answer from the team to case id, as an operator would.
func (f *Reports) TeamAnswers(id int64, text string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &f.Saved[id-1]
	r.Messages = append(r.Messages, store.ReportMessage{ID: int64(len(r.Messages) + 1), FromTeam: true, By: "op", Text: text, At: at})
	r.Turn = operator.TheirsTurn
}
