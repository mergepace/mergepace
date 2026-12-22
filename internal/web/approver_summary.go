package web

import (
	"context"
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/stats"
)

// The approver summary in the server (docs/design/recovery/README.md,
// "Other uses of the helper"; #161): for a pull request that waits for a
// person's approval, the repository's helper writes at most five short
// lines from Mergepace's own facts (recovery.ApproverFacts: no title,
// body, comment or diff). It is made once per head: the answer is kept
// for that key, in the database too, so a page that shows it again, a
// restart or another run never asks again and spends no second check. It counts against the same monthly
// checks as recovery (askwho.Chooser.Ask), is plain text a page escapes, and never
// approves or changes a decision. Only the hosted model and an
// organization's own model key are asked; with rules only (or an agent
// helper) there is no summary and nothing is shown.

const (
	// approverMemory bounds how many summaries one server copy keeps.
	approverMemory = 2000
	// approverRetryAfter is how long a head whose helper didn't answer
	// waits before one more try.
	approverRetryAfter = 10 * time.Minute
	// approverTimeout bounds one ask, the helper's answer included.
	approverTimeout = 30 * time.Second
	// approverRunTimeout bounds the whole of one, with the reads and the
	// save around the ask.
	approverRunTimeout = 45 * time.Second
)

// ApproverSummary is a made summary: its lines (plain text, at most
// recovery.MaxSummaryLines) and who suggested them ("the hosted model").
type ApproverSummary struct {
	Lines []string
	By    string
}

// Label is the words shown with the lines.
func (a ApproverSummary) Label() string { return "Suggested by " + a.By }

type approverEntry = helperEntry[ApproverSummary]

type approverMem = helperMem[approverEntry]

// approverMemory is the summaries' memory, made when missing; the caller
// holds recoveryMemory().mu.
func (m *recoveryMem) approverMemory() *approverMem {
	return helperMemoryOf(&m.approver, approverMemory)
}

// approverSummaryKey is the cache key of repo's summary: the pull request and its
// head, so a new push is a new summary.
func approverSummaryKey(repo string, f recovery.ApproverFacts) string {
	return strings.ToLower(repo) + "|" + recovery.ApproverKey(f)
}

// ApproverSummaryKept is the summary already made for f's pull request at
// its head, with no ask and no read of any other service: what a page
// shows first. ok is false when none was made.
func (s *Server) ApproverSummaryKept(repo string, f recovery.ApproverFacts) (ApproverSummary, bool) {
	return recoveryKept(s.recoveryMemory(), (*recoveryMem).approverMemory, approverSummaryKey(repo, f))
}

// MakeApproverSummary makes f's summary when none is kept for its head
// and the repository's helper is a model (the hosted model or the
// organization's own key) with checks left this month, then keeps and
// returns it. It asks at most once per head (a helper that didn't answer
// is tried again after approverRetryAfter). It waits for the helper, so it
// is never called on a page's request path: a caller runs it in the
// background (goBackground). ok is false when there is nothing to show.
func (s *Server) MakeApproverSummary(ctx context.Context, repo string, f recovery.ApproverFacts) (ApproverSummary, bool) {
	if f.PR <= 0 || f.Head == "" || s.Recovery.Store == nil || s.Router == nil {
		return ApproverSummary{}, false
	}
	return helperMakeOnce(s, (*recoveryMem).approverMemory, approverSummaryKey(repo, f), approverRetryAfter, func() approverEntry {
		return s.askApprover(ctx, repo, f)
	})
}

// askApprover asks the helper once for f's summary.
func (s *Server) askApprover(ctx context.Context, repo string, f recovery.ApproverFacts) approverEntry {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return approverEntry{} // settings unreadable: nothing asked (fail closed), tried again later
	}
	if !s.asking().Default(cfg).HelperUse(helperuse.ApproverSummary) || s.Recovery.Uses.Store == nil {
		return approverEntry{} // switched off, or nowhere to keep it: nothing asked, looked at again later
	}
	if sum, found, err := s.savedApproverSummary(ctx, repo, f); err != nil {
		return approverEntry{} // not known if it was made before: not asked again blindly
	} else if found {
		return approverEntry{made: true, final: true, sum: sum}
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	picks, why := s.asking().Picks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: a summary has no rules' words
	if len(picks) == 0 {
		return approverEntry{final: why == ""}
	}
	ctx, cancel := context.WithTimeout(ctx, approverTimeout)
	defer cancel()
	pick, raw, _ := s.asking().Ask(ctx, s.Recovery.Store, repo, picks, why, recovery.ApproverInstructions, recovery.ApproverCase(f))
	if raw == "" {
		return approverEntry{} // no answer or no checks left: tried again later
	}
	lines := recovery.CheckSummary(raw)
	if len(lines) == 0 {
		return approverEntry{final: true} // an answer that can't be shown: not asked again for this head
	}
	sum := ApproverSummary{Lines: lines, By: askwho.PickName(pick)}
	// Kept before it is shown, so a restart or another copy reads it back
	// rather than ask again. Who wrote it and the head it is about are kept
	// as the labels of its first two numbers.
	change := helperuse.Change{Kind: helperuse.KindSummary, Target: approverTarget(f), Lines: lines,
		Numbers: []helperuse.Number{{Label: suggestedByLabel + sum.By}, {Label: approverHeadLabel + f.Head}}}
	if _, err := s.Recovery.Uses.Keep(ctx, repo, helperuse.ApproverSummary, []helperuse.Change{change}, s.Now()); err != nil {
		s.Log.Warn("approver summary: keeping it", "repo", repo, "pr", f.PR, "err", err)
		return approverEntry{}
	}
	return approverEntry{made: true, final: true, sum: sum}
}

const (
	suggestedByLabel  = "Suggested by "
	approverHeadLabel = "Head "
)

func approverTarget(f recovery.ApproverFacts) string { return "#" + strconv.Itoa(f.PR) }

// savedApproverSummary is the summary kept for f's pull request at its head
// (made here, on another copy or before a restart); found false for none.
func (s *Server) savedApproverSummary(ctx context.Context, repo string, f recovery.ApproverFacts) (sum ApproverSummary, found bool, err error) {
	rows, err := s.Recovery.Uses.Waiting(ctx, repo, helperuse.ApproverSummary)
	if err != nil {
		return sum, false, err
	}
	for _, r := range rows {
		c := r.Change
		if c.Target == approverTarget(f) && len(c.Numbers) == 2 && c.Numbers[1].Label == approverHeadLabel+f.Head && helperuse.Check(helperuse.ApproverSummary, c) == nil {
			return ApproverSummary{Lines: c.Lines, By: strings.TrimPrefix(c.Numbers[0].Label, suggestedByLabel)}, true, nil
		}
	}
	return sum, false, nil
}

// approverFactsOf is what the helper may know about a pull request that
// waits for a person, from its merge decision as kept: never its title,
// text or diff. rounds is filled in by the caller.
func approverFactsOf(pr int, ph stats.PhaseResult, ans mergeAnswer) recovery.ApproverFacts {
	m := ans.facts
	f := recovery.ApproverFacts{PR: pr, Head: ans.Head, Files: m.Files, Partial: m.Partial,
		Added: m.Added, Deleted: m.Lines - m.Added, Rule: "needs_a_person", Risk: "normal", Rounds: -1}
	if m.CIState == "passing" {
		f.Checks = append(f.Checks, recovery.ApproverCheck{Name: "CI", Passed: true})
	}
	for _, c := range m.AgentChecks {
		if !c.Skipped {
			f.Checks = append(f.Checks, recovery.ApproverCheck{Name: c.Name, Passed: c.Passed})
		}
	}
	switch {
	case m.NeedsPerson:
		f.Rule = "changes_agent_rules_or_ci"
	case m.Setup:
		f.Rule = "setup_change"
	case ph.LineKind == stats.LineRisky:
		f.Rule = "risky_files"
	case ph.LineKind == stats.LineAlert:
		f.Rule = "security_alert_open"
	}
	if ans.risky || ans.alerts || m.NeedsPerson || f.Rule == "risky_files" || f.Rule == "security_alert_open" {
		f.Risk = "high"
	}
	return f
}

// approverSummaryFor is the summary to show for a pull request that waits
// for a person: the one kept for its head, or none yet, and then one is
// made in the background and shows the next time the cards are read.
func (s *Server) approverSummaryFor(repo string, f recovery.ApproverFacts, task string) *ApproverSummary {
	if f.PR <= 0 || f.Head == "" || s.Router == nil || s.Recovery.Store == nil || s.Recovery.Uses.Store == nil {
		return nil
	}
	if sum, ok := s.ApproverSummaryKept(repo, f); ok {
		return &sum
	}
	if helperTried(s, (*recoveryMem).approverMemory, approverSummaryKey(repo, f), approverRetryAfter) {
		return nil
	}
	s.goBackground("approver summary", func() {
		ctx, cancel := context.WithTimeout(background(context.Background(), "approver summary"), approverRunTimeout)
		defer cancel()
		if s.TaskRounds != nil && task != "" {
			if got, err := s.TaskRounds.TaskRounds(ctx, strings.ToLower(repo), []string{task}); err == nil {
				f.Rounds = got[task].Rounds
			}
		}
		s.MakeApproverSummary(ctx, repo, f)
	})
	return nil
}

// approverFold is sum as a folded block, for the Needs-you row and the task
// page: its lines as escaped text, with who suggested them; nil for none.
func approverFold(sum *ApproverSummary) *uiFold {
	if sum == nil || len(sum.Lines) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("<ul>")
	for _, l := range sum.Lines {
		b.WriteString("<li>" + template.HTMLEscapeString(l) + "</li>")
	}
	b.WriteString("</ul>")
	return &uiFold{Summary: "What to look at · " + sum.Label(), Extra: template.HTML(b.String())}
}
