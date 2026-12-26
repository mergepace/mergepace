// Package alreadydone decides what happens when a builder gives a task back
// because its "Done when" already holds (release_claim reason
// already_done, #64). Facts decide, and two agents are needed:
//
//   - the builder gives the claim back with a one-line why and the proof
//     (tests, files or pull requests that show it): without both, the
//     give-back is refused and the claim is kept (ProofProblem);
//   - the claim is saved (Store) before the claim ends, so the task is held
//     for everyone while it waits, and the give-back doesn't count toward
//     "given back twice": nothing was given up on;
//   - Mergepace starts a reviewer for it, who checks the task's "Done when"
//     against the proof and answers done or not done with a one-line
//     reason (Judge). The agent that said it is done can never be the one
//     that confirms it (ErrSameAgent);
//   - done: the task is ended through its own source with a summary
//     (CloseComment); for a git host issue that needs the same opt-in as
//     Mergepace's other writes there, and without it a person closes it
//     with one button;
//   - not done: the task is handed out again as usual, with the reviewer's
//     reason (RefusedLine), and an already_done give-back of the same task
//     is refused while that verdict is kept (AgainProblem).
//
// Everything an agent wrote here (why, proof, reason) is outside text: it
// is shown as someone's words and never read as an instruction or a rule.
// The package holds no state and makes no calls: the caller saves and
// reads through Store and does the writes.
package alreadydone

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/plaintext"
)

// Reason is release_claim's reason for a task whose "Done when" already
// holds.
const Reason = "already_done"

const (
	// MaxLine is the longest why or reason, in characters.
	MaxLine = 200
	// MaxProof is the most proof items one give-back sends.
	MaxProof = 10
	// MaxProofItem is the longest proof item, in characters.
	MaxProofItem = 200
	// Keep is how long a claim is kept: a pending or confirmed one holds
	// its task at most this long, and a refused one keeps its reason (and
	// refuses another already_done give-back) as long.
	Keep = 7 * 24 * time.Hour
	// MostKept bounds a repository's saved claims, and those one read
	// takes.
	MostKept = 200
	// MaxChecks is how many reviewer runs are started for one claim: after
	// that many ended without a verdict, none is started again and the
	// claim waits out PendingWait.
	MaxChecks = 2
	// CheckIdle is how long one reviewer run started for a claim keeps it
	// before another may be started.
	CheckIdle = 2 * time.Hour
	// PendingWait is how long a claim waits for a verdict: room for
	// MaxChecks reviewer runs and one more CheckIdle. Past it, the claim
	// counts as not confirmed and stops holding its task, which goes back
	// to the queue by itself (no reviewer answered, or none could be
	// started), so no task stays held with nobody able to free it.
	PendingWait = (MaxChecks + 1) * CheckIdle
)

// State is where a claim stands.
type State string

const (
	// Pending: waiting for a reviewer's verdict. The task is held.
	Pending State = "pending"
	// Done: a reviewer agreed. The task is held until it is ended (by
	// Mergepace, or by a person where Mergepace may not write).
	Done State = "done"
	// NotDone: a reviewer disagreed. The task is handed out as usual.
	NotDone State = "not_done"
)

// Claim is one builder's claim that a task is already done, and the
// reviewer's verdict on it once there is one.
type Claim struct {
	Repo, Task string
	// Agent is the builder's agent ("login/name") and StartID its run's
	// start ("" when not started by Mergepace).
	Agent, StartID string
	// Why and Proof are the builder's words: outside text.
	Why   string
	Proof []string
	At    time.Time
	State State
	// Reviewer, ReviewerStart and Verdict say who decided and why (the
	// reviewer's one line, outside text); DecidedAt when.
	Reviewer, ReviewerStart, Verdict string
	DecidedAt                        time.Time
}

// Holds says whether c keeps its task from being handed out at now: it
// waits for a verdict and is younger than PendingWait, or was confirmed
// and not ended yet and is younger than Keep.
func (c Claim) Holds(now time.Time) bool {
	switch c.State {
	case Pending:
		return now.Sub(c.At) < PendingWait
	case Done:
		return now.Sub(c.At) < Keep
	}
	return false
}

// GoesBackAt is when a confirmed claim nobody closed stops holding its
// task, which then goes back to the queue by itself.
func (c Claim) GoesBackAt() time.Time { return c.At.Add(Keep) }

// BackAt is when a pending claim stops holding its task without a verdict.
func (c Claim) BackAt() time.Time { return c.At.Add(PendingWait) }

// Lapsed says whether c waited PendingWait for a verdict and got none, and
// is still kept at now: not confirmed, so its task is handed out as usual.
func (c Claim) Lapsed(now time.Time) bool {
	age := now.Sub(c.At)
	return c.State == Pending && age >= PendingWait && age < Keep
}

// Refused is the reviewer's reason when c was refused and is still kept at
// now.
func (c Claim) Refused(now time.Time) (string, bool) {
	if c.State != NotDone || now.Sub(c.At) >= Keep {
		return "", false
	}
	return c.Verdict, true
}

// Store keeps the claims in the database, so every server copy and a
// restart hold the same tasks and start no second reviewer for one.
type Store interface {
	// SaveDoneClaim keeps c (one per task: a later one replaces it) and
	// bounds repo's rows by Keep and MostKept.
	SaveDoneClaim(ctx context.Context, c Claim) error
	// DoneClaims is repo's claims, at most most, the newest first.
	DoneClaims(ctx context.Context, repo string, most int) ([]Claim, error)
	// DecideDoneClaim saves c's verdict only while the claim saved for
	// c's task is still the pending one made at c.At (ok false
	// otherwise: decided already, or replaced).
	DecideDoneClaim(ctx context.Context, c Claim) (ok bool, err error)
	// EndDoneClaim deletes repo's claim on task made at or before
	// through.
	EndDoneClaim(ctx context.Context, repo, task string, through time.Time) error
}

// Find is the claim on task in list (refs compare in any case).
func Find(list []Claim, task string) (Claim, bool) {
	for _, c := range list {
		if strings.EqualFold(c.Task, task) {
			return c, true
		}
	}
	return Claim{}, false
}

// line says whether s is one line of plain text of at most MaxLine
// characters, not empty.
func line(s string, most int) bool {
	s = strings.TrimSpace(s)
	return s != "" && len([]rune(s)) <= most && plaintext.Plain(s) && !strings.ContainsAny(s, "\r\n")
}

// CleanProof is proof with each item trimmed and the empty ones dropped.
func CleanProof(proof []string) []string {
	var out []string
	for _, p := range proof {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ProofProblem is what is wrong with an already_done give-back's why and
// proof, in words that say what to send, or "" when they will do.
func ProofProblem(why string, proof []string) string {
	proof = CleanProof(proof)
	switch {
	case strings.TrimSpace(why) == "":
		return fmt.Sprintf("Not given back: reason %s needs why, one line saying what already does the task. Your claim is kept.", Reason)
	case !line(why, MaxLine):
		return fmt.Sprintf("Not given back: send why as one line of plain text, at most %d characters. Your claim is kept.", MaxLine)
	case len(proof) == 0:
		return fmt.Sprintf("Not given back: reason %s needs proof, the tests, files or pull requests that show the task's Done when already holds (for example internal/web/login_test.go or #123). Your claim is kept.", Reason)
	case len(proof) > MaxProof:
		return fmt.Sprintf("Not given back: send at most %d proof items. Your claim is kept.", MaxProof)
	}
	for _, p := range proof {
		if !line(p, MaxProofItem) {
			return fmt.Sprintf("Not given back: send each proof item as one line of plain text, at most %d characters: a test, a file or a pull request. Your claim is kept.", MaxProofItem)
		}
	}
	return ""
}

// AgainProblem is the refusal of an already_done give-back of a task whose
// saved claim c (ok: there is one) a reviewer refused, while it is kept at
// now; "" otherwise.
func AgainProblem(c Claim, ok bool, now time.Time) string {
	if !ok {
		return ""
	}
	if reason, refused := c.Refused(now); refused {
		return "Not given back: a reviewer already checked that " + c.Task + " is done and disagreed (their words: " + quote(reason) + "). Do the work, or give the claim back without a reason. Your claim is kept."
	}
	if c.Lapsed(now) {
		return "Not given back: a builder already said " + c.Task + " is done and no reviewer could check it in time. Do the work, or give the claim back without a reason. Your claim is kept."
	}
	if c.Holds(now) {
		return "Not given back: " + c.Task + " already waits for a reviewer to check that it is done. Give the claim back without a reason. Your claim is kept."
	}
	return ""
}

// Verdict is a reviewer's answer on a claim.
type Verdict struct {
	// Agent is the reviewer's agent ("login/name"), StartID its run's
	// start.
	Agent, StartID string
	// Done is true when the task's Done when holds.
	Done bool
	// Reason is the reviewer's one line: for done, the summary the task is
	// ended with; for not done, what is still missing.
	Reason string
}

var (
	// ErrSameAgent: the agent that said the task is done can't confirm it.
	ErrSameAgent = errors.New("The agent that said this task is already done can't check it. Nothing changed: another reviewer checks it.")
	// ErrNotPending: the claim was decided already, or there is none.
	ErrNotPending = errors.New("This task doesn't wait for a check that it is already done (it was decided already, or nobody said so). Nothing changed: stop here.")
	// ErrBadReason: the verdict's reason isn't one line of plain text.
	ErrBadReason = fmt.Errorf("Send reason as one line of plain text, at most %d characters: for done, what shows the Done when holds; for not done, what is still missing. Nothing changed.", MaxLine)
)

// Judge is c decided by v at now. It refuses (and changes nothing) when c
// isn't pending (or waited past PendingWait: its task went back), when v comes from c's own agent or run, and when v's
// reason isn't one line of plain text.
func Judge(c Claim, v Verdict, now time.Time) (Claim, error) {
	if c.State != Pending || !c.Holds(now) {
		return c, ErrNotPending
	}
	if sameAgent(c, v) {
		return c, ErrSameAgent
	}
	if !line(v.Reason, MaxLine) {
		return c, ErrBadReason
	}
	c.State = NotDone
	if v.Done {
		c.State = Done
	}
	c.Reviewer, c.ReviewerStart, c.Verdict, c.DecidedAt = v.Agent, v.StartID, strings.TrimSpace(v.Reason), now
	return c, nil
}

// sameAgent says whether v comes from the agent or the run that made c.
// An unnamed agent on either side counts as the same (fail closed).
func sameAgent(c Claim, v Verdict) bool {
	if strings.TrimSpace(v.Agent) == "" || strings.TrimSpace(c.Agent) == "" {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(c.Agent), strings.TrimSpace(v.Agent)) {
		return true
	}
	return c.StartID != "" && strings.EqualFold(c.StartID, v.StartID)
}

// quote is outside text as a code span that can't break out of it, notify
// anyone or link an issue.
func quote(s string) string {
	s = strings.NewReplacer("`", "'", "@", "@\u200b", "#", "#\u200b").Replace(strings.TrimSpace(s))
	return "`" + s + "`"
}

// CloseComment is the comment a task is ended with once a reviewer agreed
// (c is Done): what happened, the agents' own words as code, and what
// next.
func CloseComment(c Claim) string {
	items := make([]string, 0, len(c.Proof))
	for _, p := range c.Proof {
		items = append(items, quote(p))
	}
	return "**Closed: this task was already done.** A builder agent said its Done when already holds, and a reviewer agent checked and agreed.\n\n" +
		"The builder's words: " + quote(c.Why) + ". Proof: " + strings.Join(items, ", ") + ".\n\n" +
		"The reviewer's words: " + quote(c.Verdict) + ".\n\n" +
		"**Next:** nothing to do. If something is still missing, open this again and Mergepace hands it out."
}

// RefusedLine is what a builder handed the task again is told about c's
// verdict (c is NotDone): the reviewer's words, as theirs.
func RefusedLine(c Claim) string {
	return "An earlier builder said " + c.Task + " is already done; a reviewer checked and disagreed. The reviewer's words: " + quote(c.Verdict) + ". Do the work."
}

// StartReason is what a reviewer started to check c is told.
func StartReason(c Claim) string {
	return fmt.Sprintf("Mergepace started you: a builder said task %s in %s is already done. Check its Done when against the proof and answer with check_done.", c.Task, c.Repo)
}
