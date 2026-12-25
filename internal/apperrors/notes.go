package apperrors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/safe"
)

// The helper's notes on a task made from an error (docs/design/errors/
// README.md, "What the helper does", "What it may see"): one check for each
// new kind of error, through the same helper, checks and switch as the
// helper's other uses (helper_uses.errors). The helper gets names from the
// code only (recovery.ErrorNotesCase), unless the repository's
// app_errors.helper_sees reads text when it is asked (Noter.SeesText): then
// the error's message too, cleaned (Clean) and cut to MaxHelperText. The
// choice is read again for every question, so turning it back to names
// stops the text at once, for errors already saved too, and a choice that
// can't be read is names. Its answer is checked
// (recovery.CheckErrorNotes) the same way whatever it was sent: anything
// else is dropped and the task stands without notes, so an instruction in
// an error's text can change no more than the notes.
//
// Its notes are shown as text and never change what happens, but for one
// thing: "same as" another open error task makes this task wait for that
// one's fix. A waiting task is held as a person's to start (AskBy, so
// Start now hands it out) and is handed out when its error is seen again
// or after WaitFor. A crash never waits. The wait is saved (Waits), so a
// restart or another server copy hands it out on time.

// NotesWait is the longest the helper is waited for. Past it the task is
// made at once without notes.
const NotesWait = 30 * time.Second

// WaitFor is the longest a task waits for the task the helper thinks has
// the same cause.
const WaitFor = 7 * 24 * time.Hour

// Notes is the helper's checked answer, with who gave it.
type Notes struct {
	By string // the helper's name, shown as "Suggested by <By>"
	// Text: the helper got the error's text too (cleaned), so the task
	// doesn't say "from names in the code only".
	Text bool
	recovery.ErrorNotes
}

// Asker asks the helper one question for repo, the way its other uses do
// (askwho): raw is "" when there is no helper, no checks are left this
// month or no answer came. by is the name of who answered.
type Asker interface {
	AskErrorNotes(ctx context.Context, repo, system, user string) (by, raw string)
}

// Wait is a task held because the helper thinks it shares a cause with
// another open error task. Task is the task as it is handed out once the
// wait ends.
type Wait struct {
	Ref   string    // the waiting task
	For   string    // the task it waits for
	Since time.Time // when it started waiting
	Task  Task
}

// Covers are the kind refs of the errors w's task is about: all of a
// task for many errors, else its own ref. Seeing any of them ends the wait.
func (w Wait) Covers() []string {
	if k := strings.Fields(w.Task.Kinds); len(k) > 0 {
		return k
	}
	return []string{w.Ref}
}

// Waits keeps the waits across restarts and server copies.
type Waits interface {
	SaveErrorWait(ctx context.Context, repo string, w Wait) error
	ErrorWaits(ctx context.Context, repo string) ([]Wait, error)
	// EndErrorWait ends ref's wait; ended is false when it had none
	// (another copy ended it first), so only one copy hands it out.
	EndErrorWait(ctx context.Context, repo, ref string) (ended bool, err error)
}

// Noter adds the helper's notes to a new task. It holds no Server and no
// store: the server gives it what it needs. A Maker with no Noter, or a
// Noter missing On, Ask or Open, makes its tasks without notes.
type Noter struct {
	// On says whether repo's helper may add notes (config's
	// HelperUse(helperuse.Errors): off with rules only).
	On  func(ctx context.Context, repo string) bool
	Ask Asker
	// Open lists repo's open tasks made from an error, by their names.
	Open func(ctx context.Context, repo string) ([]recovery.OpenError, error)
	// Exists says whether path is a file in repo. Without it no file is
	// kept.
	Exists func(ctx context.Context, repo, path string) bool
	// Waits keeps the waits. Without it no task waits.
	Waits Waits
	// Wait is how long the helper is waited for: NotesWait when 0.
	Wait time.Duration
	// SeesText says whether repo's app_errors.helper_sees in force
	// (config.AppErrorsInForce) is text, read for every question: false
	// when it is names or can't be read. Without it the helper gets names
	// only.
	SeesText func(ctx context.Context, repo string) bool
}

// text is r's text as the helper may get it: cleaned, only while repo's
// helper_sees reads text; "" otherwise.
func (n *Noter) text(ctx context.Context, repo string, r Report) string {
	if n.SeesText == nil || !n.SeesText(ctx, repo) {
		return ""
	}
	return Clean(r.Text)
}

// facts is r's names and counts for the helper: never its text.
func facts(r Report) recovery.ErrorFacts {
	return recovery.ErrorFacts{Type: r.Type, File: r.File, Function: r.Function, Version: r.Version,
		Fatal: r.Fatal, Count: r.Count, People: r.People}
}

// notes asks the helper about r, once; ok false when there is nothing to
// show (no helper, no checks left, no answer in time, or an answer that
// doesn't pass the check).
func (n *Noter) notes(ctx context.Context, repo string, r Report) (Notes, bool) {
	if n == nil || n.On == nil || n.Ask == nil || n.Open == nil || !n.On(ctx, repo) {
		return Notes{}, false
	}
	wait := n.Wait
	if wait <= 0 {
		wait = NotesWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	open, err := n.Open(ctx, repo)
	if err != nil {
		return Notes{}, false
	}
	type answer struct{ by, raw string }
	got := make(chan answer, 1)
	text := n.text(ctx, repo, r)
	user := recovery.ErrorNotesCaseText(facts(r), text, open)
	safe.Go("app errors: the helper's notes", func() {
		by, raw := n.Ask.AskErrorNotes(ctx, repo, recovery.ErrorNotesInstructions, user)
		got <- answer{by, raw}
	})
	var a answer
	select {
	case a = <-got:
	case <-ctx.Done():
		return Notes{}, false // no answer in time: made at once without notes
	}
	if a.raw == "" {
		return Notes{}, false
	}
	exists := func(p string) bool { return n.Exists != nil && n.Exists(ctx, repo, p) }
	checked, ok := recovery.CheckErrorNotes(a.raw, recovery.ErrorOpenRefs(open), exists)
	if !ok {
		return Notes{}, false
	}
	return Notes{By: plain(strings.Join(strings.Fields(a.by), " ")), Text: text != "", ErrorNotes: checked}, true
}

// noted is t with the helper's notes about r, and the wait to save when the
// helper names a task with the same cause (nil when t doesn't wait). A
// crash never waits, and with no Waits nothing does.
func (m *Maker) noted(ctx context.Context, repo string, t Task, r Report) (Task, *Wait) {
	n, ok := m.Notes.notes(ctx, repo, r)
	if !ok {
		return t, nil
	}
	t.Notes = &n
	t.DoneWhen += notesText(n)
	if n.SameAs == "" || r.Fatal || m.Notes.Waits == nil {
		return t, nil
	}
	w := &Wait{Ref: t.Ref, For: n.SameAs, Since: m.Now().UTC(), Task: t}
	t.By, t.WaitsFor = AskBy, n.SameAs
	t.DoneWhen += fmt.Sprintf("\nWaits for %s: the helper thinks they share a cause. It is handed out when this error is seen again, after 7 days, or when a person starts it.\n", quote1(n.SameAs, 60))
	return t, w
}

// notesText is n as the task shows it: the helper's text, quoted line by
// line, so no line of it reads as a field.
func notesText(n Notes) string {
	var b strings.Builder
	from := "from names in the code only"
	if n.Text {
		from = "from names in the code and the error's text, cleaned"
	}
	fmt.Fprintf(&b, "\nSuggested by %s, %s. A suggestion, not a fact:\n", quote1(n.By, 80), from)
	lines := []string{"Title: " + n.Title, "Likely cause: " + n.Cause, "How bad: " + howBad(n.HowBad)}
	if len(n.Files) > 0 {
		lines = append(lines, "Files to look at: "+strings.Join(n.Files, ", "))
	}
	b.WriteString(quoteBlock(strings.Join(lines, "\n")))
	return b.String()
}

func howBad(s string) string {
	switch s {
	case recovery.BadEveryone:
		return "broken for everyone"
	case recovery.BadSome:
		return "broken for some people"
	}
	return "small"
}

// hold saves w before its task is written, so a waiting task is never left
// with no saved wait to end it. ok false when it couldn't be saved: the
// task is then made without waiting, so no error is lost.
func (m *Maker) hold(ctx context.Context, repo string, w Wait) bool {
	if err := m.Notes.Waits.SaveErrorWait(ctx, repo, w); err != nil {
		m.Log.Warn("app errors: couldn't save a task's wait; it is handed out at once", "repo", repo, "err", err)
		return false
	}
	return true
}

// unhold ends w after its task couldn't be written.
func (m *Maker) unhold(ctx context.Context, repo, ref string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := m.Notes.Waits.EndErrorWait(ctx, repo, ref); err != nil {
		m.Log.Warn("app errors: couldn't end a wait after a failed write", "repo", repo, "err", err)
	}
}

// Release hands out repo's waiting tasks whose wait is over: those of a
// kind in seen (seen again), and those waiting WaitFor or longer. Saw calls
// it with what it was told; the server may call it with no reports on its
// pace, so a task whose error stays quiet is still handed out after 7 days.
// A wait that another server copy ended first is left to it; a task that
// couldn't be written waits again and is tried at the next call.
func (m *Maker) Release(ctx context.Context, repo string, seen []Report) error {
	if m.Notes == nil || m.Notes.Waits == nil {
		return nil
	}
	repo = strings.ToLower(repo)
	waits, err := m.Notes.Waits.ErrorWaits(ctx, repo)
	if err != nil || len(waits) == 0 {
		return err
	}
	again := map[string]bool{}
	for _, r := range seen {
		again[kindRef(r)] = true
	}
	now := m.Now()
	var errs []error
	for _, w := range waits {
		if !slices.ContainsFunc(w.Covers(), func(k string) bool { return again[k] }) && now.Sub(w.Since) < WaitFor {
			continue
		}
		if _, err := m.handOut(ctx, repo, w); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// handOut ends w's wait and writes its task as it is handed out. handed is
// false when another copy ended the wait first (it hands the task out). A
// task that couldn't be written waits again, so the next call tries again.
func (m *Maker) handOut(ctx context.Context, repo string, w Wait) (handed bool, err error) {
	ended, err := m.Notes.Waits.EndErrorWait(ctx, repo, w.Ref)
	if err != nil || !ended {
		return false, err
	}
	t := w.Task
	t.By = byInForce(t.By, m.Act(ctx, repo))
	if err := m.Tasks.PutErrorTask(ctx, repo, t); err != nil {
		errs := []error{fmt.Errorf("app errors: couldn't hand out a waiting task: %w", err)}
		if serr := m.Notes.Waits.SaveErrorWait(ctx, repo, w); serr != nil {
			errs = append(errs, serr)
		}
		return false, errors.Join(errs...)
	}
	return true, nil
}

// Waiting says whether repo's task ref is waiting for another one now, from
// the saved waits.
func (m *Maker) Waiting(ctx context.Context, repo, ref string) (bool, error) {
	if m == nil || m.Notes == nil || m.Notes.Waits == nil {
		return false, nil
	}
	waits, err := m.Notes.Waits.ErrorWaits(ctx, strings.ToLower(repo))
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(waits, func(w Wait) bool { return w.Ref == ref }), nil
}

// StartNow is a person's Start now: it ends repo's task ref's wait and hands
// the task out as the choice in force says. started is false when it
// wasn't waiting (a second press, or another copy got there first), and
// nothing changes then.
func (m *Maker) StartNow(ctx context.Context, repo, ref string) (started bool, err error) {
	if m == nil || m.Notes == nil || m.Notes.Waits == nil {
		return false, nil
	}
	repo = strings.ToLower(repo)
	waits, err := m.Notes.Waits.ErrorWaits(ctx, repo)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(waits, func(w Wait) bool { return w.Ref == ref })
	if i < 0 {
		return false, nil
	}
	return m.handOut(ctx, repo, waits[i])
}
