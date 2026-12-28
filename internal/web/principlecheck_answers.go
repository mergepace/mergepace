package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/store"
)

// reviewAnswersKey is the version of the reviewer-checked principles
// rules: their saved answers are used only while it is the same. What a
// reviewer is asked (the text), which files it looks at (applies to,
// except in) and the level it comes from (which reviews may answer it)
// are in it; what happens when it fails isn't (that changes no answer).
func reviewAnswersKey(rules []agentrules.Rule) string {
	type one struct {
		ID        string   `json:"id"`
		By        string   `json:"by"`
		Text      string   `json:"text"`
		AppliesTo []string `json:"applies_to,omitempty"`
		ExceptIn  []string `json:"except_in,omitempty"`
		Level     string   `json:"level"`
	}
	list := make([]one, len(rules))
	for i, r := range rules {
		list[i] = one{ID: r.ID, By: r.CheckedBy, Text: r.Text, AppliesTo: r.Principle.AppliesTo, ExceptIn: r.ExceptIn, Level: r.From.Level}
	}
	b, _ := json.Marshal(struct {
		V     int   `json:"v"`
		Rules []one `json:"rules"`
	}{1, list})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// reviewAnswerList is the answers of byReviewer for rules, in order: a
// principle no counting review answered yet is waiting for review.
func reviewAnswerList(rules []agentrules.Rule, byReviewer map[string]principles.Result) []store.PrincipleResult {
	out := make([]store.PrincipleResult, len(rules))
	for i, r := range rules {
		res, ok := byReviewer[r.ID]
		if !ok {
			res = principles.Result{Outcome: waitingForReview}
		}
		out[i] = store.PrincipleResult{ID: r.ID, Result: string(res.Outcome), Reason: res.Reason}
	}
	return out
}

// saveReviewAnswers saves what the reviews on ans's head answer for
// rules, the reviewer-checked principles (#5528), unless the same is
// saved already (one read, no write). A save that fails is logged: the
// next check saves again, and meanwhile Let it merge and the send back
// see only what was saved before (fail closed: nothing is offered or
// sent back on an unread answer).
func (s *Server) saveReviewAnswers(ctx context.Context, ans mergeAnswer, rules []agentrules.Rule, byReviewer map[string]principles.Result) {
	db := s.reviewStore()
	if db == nil || len(rules) == 0 || ans.PR <= 0 || ans.Head == "" {
		return
	}
	version, answers := reviewAnswersKey(rules), reviewAnswerList(rules, byReviewer)
	if v, saved, ok, err := db.PrincipleReviewAnswers(ctx, ans.Repo, ans.PR, ans.Head); err == nil && ok && v == version && slices.Equal(saved, answers) {
		return
	}
	if err := db.SavePrincipleReviewAnswers(ctx, ans.Repo, ans.PR, ans.Head, version, answers, s.Now()); err != nil {
		s.Log.Debug("merge check: couldn't save the reviewers' principle answers; they are saved again next time", "repo", ans.Repo, "pr", ans.PR, "err", err)
	}
}

// savedReviewAnswers is the reviewer answers saved for head under rules,
// the reviewer-checked principles in force, by id. ok is false when they
// couldn't be read; answers saved for another head or under other
// principles, or none saved, give none with ok true.
func (s *Server) savedReviewAnswers(ctx context.Context, repo string, pr int, head string, rules []agentrules.Rule) (map[string]principles.Result, bool) {
	db := s.reviewStore()
	if db == nil || len(rules) == 0 {
		return nil, true
	}
	v, saved, found, err := db.PrincipleReviewAnswers(ctx, repo, pr, head)
	if err != nil {
		s.Log.Debug("principles: couldn't read the saved reviewer answers; no builder is sent back and no Let it merge is offered for this pull request this time", "repo", repo, "pr", pr, "err", err)
		return nil, false
	}
	if !found || v != reviewAnswersKey(rules) || len(saved) != len(rules) {
		return nil, true
	}
	out := make(map[string]principles.Result, len(rules))
	for i, r := range rules {
		a := saved[i]
		o := principles.Outcome(a.Result)
		if a.ID != r.ID || (o != principles.Pass && o != principles.Fail && o != principles.NotTouched && o != waitingForReview) {
			return nil, true
		}
		out[r.ID] = principles.Result{Outcome: o, Reason: a.Reason}
	}
	return out, true
}

// savedSendBack is the Send-back principles failing on head as the merge
// check saved them (#4120), worked out with the principles in force as
// sendBackFails does from a report. ok is false when that couldn't be read
// (the principles, the saved patterns or the saved results): nothing is
// decided from it and nothing is kept. Results saved for another head,
// under other principles, or none saved give no failing principle with ok
// true. It makes no code host call: a repository whose visibility isn't
// known counts as public (the strictest way to show them).
func (s *Server) savedSendBack(ctx context.Context, repo string, pr int, head string) (failing []dispatch.FailedPrinciple, ok bool) {
	rep, ok := s.savedReport(ctx, repo, pr, head)
	if !ok {
		return nil, false
	}
	return sendBackFails(rep), true
}

// noteRulesWait notes on ans whether a rule the reviewer checks (Block
// merge or Send back) has no answer on its head yet (#1520): a reviewer agent
// is then needed whatever the merge rules ask (waitsForReviewer). Never for a
// pull request from a fork.
func noteRulesWait(ans *mergeAnswer, rep principleReport) {
	ans.rulesWait = !ans.fork && len(rep.waiting()) > 0
}

// savedRulesWait is noteRulesWait for a decision made outside the merge
// check (after a restart, say): from the results the check saved for the
// head, or, where Mergepace posts no check, decided now as can_merge does.
// What can't be read leaves it off: the check notes it when it runs.
func (s *Server) savedRulesWait(ctx context.Context, ans *mergeAnswer) {
	if ans.Draft || ans.fork || !ans.testsPass() || ans.Head == "" {
		return
	}
	if s.checksOn() && !s.checkOff(ans.Repo) {
		if rep, ok := s.savedReport(ctx, ans.Repo, ans.PR, ans.Head); ok {
			noteRulesWait(ans, rep)
		}
		return
	}
	rep, err := s.checkPrinciples(ctx, *ans)
	if err != nil {
		s.Log.Debug("dispatch: couldn't read whether a rule waits for a review", "repo", ans.Repo, "pr", ans.PR, "err", err)
		return
	}
	noteRulesWait(ans, rep)
	if rep.holds() {
		ans.Allowed, ans.MergeWith = false, ""
	}
}

// savedReport is the principles' results on head as the merge check saved
// them, under the principles in force, and the must-read lines it kept
// (keepMustRead), with the waivers given on head applied (applyWaivers): savedSendBack's and Let it merge's
// (waivableRows) read, with no code host call. The rule checks' results
// and the reviewers' answers (#5528) are joined as the check joins them
// (joinResults); a principle with only one of them saved shows from that
// one only when it fails, or when it is the rule check and no answer is
// saved for the reviewer part (as before reviewer answers were kept). ok
// is false when they couldn't be read; results saved for another head,
// under other principles, or none saved give no line with ok true.
func (s *Server) savedReport(ctx context.Context, repo string, pr int, head string) (principleReport, bool) {
	db := s.principleStore()
	if db == nil {
		return principleReport{}, false
	}
	rp := s.allRulesFor(ctx, repo)
	if rp.held() {
		return principleReport{}, false
	}
	rules, reviewed := ruleChecked(rp.Rules), reviewerChecked(rp.Rules)
	if len(rules) == 0 && len(reviewed) == 0 {
		rep := principleReport{Lines: keptMustReadLines(s, repo, pr, head)}
		s.applyWaivers(ctx, repo, pr, head, &rep)
		return rep, true
	}
	byRule, ruleOK := []principleResult(nil), false
	if len(rules) > 0 {
		version := principlesKey(rules)
		if hasKind(rules, principles.CodeWithoutTests) {
			pats, found := s.savedPatterns(ctx, repo)
			if !found {
				return principleReport{}, false
			}
			version = withPatterns(version, pats)
		}
		v, saved, found, err := db.PrincipleResults(ctx, repo, pr, head)
		if err != nil {
			s.Log.Debug("principles: couldn't read the saved principle results; no builder is sent back and no Let it merge is offered for this pull request this time", "repo", repo, "pr", pr, "err", err)
			return principleReport{}, false
		}
		if found && v == version && len(saved) == len(rules) {
			byRule, ruleOK = savedLines(rules, saved)
		}
	}
	shown := askReviewer(shownPrinciples(rp.Rules), byRule)
	byReviewer, read := s.savedReviewAnswers(ctx, repo, pr, head, reviewerChecked(shown))
	if !read {
		return principleReport{}, false
	}
	var lines []principleResult
	for _, r := range shown {
		_, answered := byReviewer[r.ID]
		ruleKnown, reviewKnown := !r.RuleChecked() || ruleOK, !r.ReviewerChecked() || answered
		switch {
		case ruleKnown && reviewKnown:
			res, reviewer := joinResults(r, byRule, byReviewer)
			lines = append(lines, principleResult{Rule: r, Result: res, Reviewer: reviewer})
		case ruleKnown: // the reviewer part isn't saved: the rule check alone
			for _, l := range byRule {
				if l.Rule.ID != r.ID {
					continue
				}
				if l.Result.Outcome == principles.AskReviewer { // no answer known yet: it waits
					l.Result, _ = joinResults(r, byRule, nil)
				}
				lines = append(lines, principleResult{Rule: r, Result: l.Result})
				break
			}
		case reviewKnown && byReviewer[r.ID].Outcome == principles.Fail: // fails whatever the rule check says
			lines = append(lines, principleResult{Rule: r, Result: byReviewer[r.ID], Reviewer: true})
		}
	}
	public := false
	for _, l := range lines {
		if countedOnly(l.Rule.From) {
			private, known := s.knownPrivate(repo)
			public = !known || !private
			break
		}
	}
	// The must-read lines its latest check decided (keepMustRead): worked
	// out from saved facts, so they join with no read of their own.
	rep := principleReport{Lines: append(lines, keptMustReadLines(s, repo, pr, head)...), Public: public}
	s.applyWaivers(ctx, repo, pr, head, &rep)
	return rep, true
}

// savedLines pairs rules with their saved results, in order; false when
// they don't match (another list of principles).
func savedLines(rules []agentrules.Rule, saved []store.PrincipleResult) ([]principleResult, bool) {
	out := make([]principleResult, len(rules))
	for i, r := range rules {
		sr := saved[i]
		o := principles.Outcome(sr.Result)
		if sr.ID != r.ID || (o != principles.Pass && o != principles.Fail && o != principles.NotTouched && o != principles.AskReviewer) {
			return nil, false
		}
		out[i] = principleResult{Rule: r, Result: principles.Result{Outcome: o, Reason: sr.Reason, File: sr.File, Line: sr.Line}}
	}
	return out, true
}
