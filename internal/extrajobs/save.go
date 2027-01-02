package extrajobs

import (
	"context"
	"errors"
	"slices"

	"github.com/mergepace/mergepace/internal/launcher"
)

// Saver saves a plan. Each method is all or nothing on its own; Save makes
// the whole plan all or nothing.
type Saver interface {
	// SetLauncherRoles gives connection id the roles now, only while it
	// still has was: false when it changed since it was read.
	SetLauncherRoles(ctx context.Context, repo, id string, was, now []launcher.Role) (bool, error)
	// SaveSettings saves every change in one save, or none of them. A
	// *SettingError says which one it refused.
	SaveSettings(ctx context.Context, repo string, changes []Change) error
}

// SettingError is a Saver's refusal of one change, by its key.
type SettingError struct {
	Key string
	Err error
}

func (e *SettingError) Error() string { return e.Key + ": " + e.Err.Error() }
func (e *SettingError) Unwrap() error { return e.Err }

// The words of a save that failed.
const (
	agentChanged = "This agent changed since you opened this page. Look again and save."
	agentUnsaved = "Mergepace couldn't save who does it just now. Try again in a minute."
	notSaved     = "Mergepace couldn't save it just now. Try again in a minute."
	rolesKept    = " Some agents kept a job that isn't on, so it starts nothing. Change it under Connections, or save again."
)

// Save saves plan p for repo, as each panel's own "Turn on" does: first the
// jobs, then every setting in one save. When one part can't be saved,
// nothing is: the jobs given are taken back, and the *RowError says which
// row and why. A job nobody turned on starts nothing, so a job that can't
// be taken back loosens nothing; the error says so.
func Save(ctx context.Context, s Saver, repo string, p Plan) error {
	var done []Job
	for _, j := range p.Jobs {
		ok, err := s.SetLauncherRoles(ctx, repo, j.Was.ID, j.Was.Serves(), j.Now.Serves())
		if err != nil || !ok {
			why := agentUnsaved
			if err == nil {
				why = agentChanged
			}
			return back(ctx, s, repo, done, rowError(j.Rows[0], why))
		}
		done = append(done, j)
	}
	if len(p.Changes) == 0 {
		return nil
	}
	if err := s.SaveSettings(ctx, repo, p.Changes); err != nil {
		row, why := p.Changes[0].Row, notSaved
		if se := (*SettingError)(nil); errors.As(err, &se) {
			if i := slices.IndexFunc(p.Changes, func(c Change) bool { return c.Key == se.Key }); i >= 0 {
				row, why = p.Changes[i].Row, se.Err.Error()
			}
		}
		return back(ctx, s, repo, done, rowError(row, why))
	}
	return nil
}

// back takes the jobs done back after e, and says in e when one couldn't be.
// It doesn't stop with the request.
func back(ctx context.Context, s Saver, repo string, done []Job, e *RowError) error {
	ctx = context.WithoutCancel(ctx)
	kept := false
	for _, j := range slices.Backward(done) {
		if ok, err := s.SetLauncherRoles(ctx, repo, j.Was.ID, j.Now.Serves(), j.Was.Serves()); err != nil || !ok {
			kept = true
		}
	}
	if kept {
		e.Why += rolesKept
	}
	return e
}

// rowError is row's refusal.
func rowError(row, why string) *RowError {
	return &RowError{Row: row, Name: offerOf(row).Name, Why: why}
}
