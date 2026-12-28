package web

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// The audit entry of each merge (#4066; docs/design/trust, section 6, "Who
// did what, and why"): one events.MergeRecorded next to pr_merged, with
// the merged commit, who merged it, the rule that allowed it and the
// approvals that counted. Everything comes from what Mergepace already
// holds when the merge's webhook arrives: the kept merge decision for that
// commit, its own merge tries and adds to the merge queue (saved, #4839)
// and the saved approvals. Nothing is read
// from the code host for it. A value that isn't known is written as
// unknown, never guessed.

// outsideRulesByPerson is the rule of a merge a person made that no
// decision of Mergepace's allowed.
const outsideRulesByPerson = "merged by a person outside Mergepace's rules"

// outsideRulesByOther is the rule of a merge an agent (or someone not
// known) made that no decision of Mergepace's allowed.
const outsideRulesByOther = "merged outside Mergepace's rules"

// mergeRuleNameMax bounds a rule's name in the audit entry (a person named
// the rule on Rules; the name is a setting, not outside text).
const mergeRuleNameMax = 60

// recordMerge adds the audit entry of pull request pr's merge, once per
// pull request (a second delivery, a restart or another server copy adds
// nothing). who is how recordEvents counted its author ("agent", "person",
// or "" when the repository's settings couldn't be read); authors the
// repository's agents.authors. The kept decision is read here: a closed
// pull request's delivery queues no check of it, so nothing has dropped it.
func (s *Server) recordMerge(repo string, pr *webhookPR, who string, authors []string) {
	if s.Events == nil || pr == nil || !pr.Merged || pr.Number <= 0 {
		return
	}
	key := "merge_recorded:" + strings.ToLower(repo) + "#" + strconv.Itoa(pr.Number)
	if !s.firstEventOnce(repo, key) {
		return
	}
	m, merger := s.mergeFacts(repo, pr, who, authors)
	e := events.Event{Repo: repo, Kind: events.MergeRecorded, PR: pr.Number, Agent: merger, Detail: events.MergeDetail(m)}
	s.Events.AddOnce(e, key, time.Time{})
	// The security reviewer's risky_merges setting starts from this saved
	// fact (#5353): one small event per risky merge, whatever the setting
	// is now, so turning it on later still sees merges from then on.
	if s.mergeRisky(repo, pr, m.Head) {
		rk := "risky_merged:" + strings.ToLower(repo) + "#" + strconv.Itoa(pr.Number)
		s.Events.AddOnce(events.Event{Repo: repo, Kind: events.RiskyMerged, PR: pr.Number}, rk, time.Time{})
	}
}

// mergeRisky says whether the merge of pr touched the merge rules' risky
// files: the kept decision made on the merged commit says so. Without one
// (a person merged outside Mergepace, a restart dropped it) it isn't
// known, which counts as risky (fail closed): a review that finds nothing
// costs less than a missed one.
func (s *Server) mergeRisky(repo string, pr *webhookPR, head string) bool {
	kept, _, ok := s.keptDecision(repo, pr.Number)
	if !ok || head == "" || !strings.EqualFold(kept.Head, head) {
		return true
	}
	return kept.risky
}

// mergeFacts works out the audit entry of pull request pr's merge, and the
// login of the person who merged it ("" when it wasn't a person, or isn't
// known).
func (s *Server) mergeFacts(repo string, pr *webhookPR, who string, authors []string) (events.Merge, string) {
	head := pr.Head.SHA
	m := events.Merge{Head: head}
	merger := ""
	if pr.MergedBy != nil && pr.MergedBy.Login != "" && who != "" {
		switch mergedByOf(mergedByMark(who, pr.User.Login, pr.MergedBy.Login, authors)) {
		case mergedByPerson:
			m.By, merger = events.MergedByPerson(), pr.MergedBy.Login
		case mergedByAgent:
			m.By = events.MergedByAgent()
		}
	}
	// A person the code host names as the merger merged it themselves, even
	// when Mergepace had added the commit to the merge queue (#4879). With no
	// merger given, or one that is an app or an agent, Mergepace's marks stand.
	if head != "" && m.By != events.MergedByPerson() && s.mergepaceMerged(repo, pr.Number, head) {
		m.By, merger = events.MergedByMergepace(), ""
	}
	// The decision counts only when it was made on the merged commit.
	var ans *mergeAnswer
	if kept, _, ok := s.keptDecision(repo, pr.Number); ok && head != "" && strings.EqualFold(kept.Head, head) {
		ans = &kept
	}
	m.ByLabel = m.By == events.MergedByMergepace() && ans != nil && ans.landLabel != ""
	switch {
	case ans != nil && ans.Allowed:
		m.Rule = mergeRuleWords(*ans)
	case m.By == events.MergedByPerson():
		m.Rule = outsideRulesByPerson
	case ans != nil && m.By != "":
		// Decided on this commit and not allowed, yet an agent merged it.
		m.Rule = outsideRulesByOther
	}
	m.Approvals, m.ApprovalsKnown = s.mergeApprovals(repo, pr, ans)
	return m, merger
}

// mergeRuleWords says in plain words which rule allowed ans: the rule's
// name and what it asks, and whether CI passed. Only settings and fixed
// words: never the decision's own reasons, which can name a pull
// request's files.
func mergeRuleWords(ans mergeAnswer) string {
	name := strings.Join(strings.Fields(ans.Name), " ")
	if name == "" {
		name = "Everything else"
	}
	if len(name) > mergeRuleNameMax {
		name = capText(name, mergeRuleNameMax)
	}
	words := name + " (" + lowerFirst(ans.Outcome.Describe()) + ")"
	if ans.CI == github.ChecksPassing {
		words += ", CI passed"
	}
	return words
}

// mergeApprovals is who approved pr's merged commit and counted: the kept
// decision's reviewers when it read them on that commit, otherwise
// unknown: known is false.
func (s *Server) mergeApprovals(repo string, pr *webhookPR, ans *mergeAnswer) (names []string, known bool) {
	if ans != nil && ans.hasFacts {
		for _, r := range ans.facts.Reviewers {
			names = append(names, reviewerNames(r)...)
		}
		return names, true
	}
	// Without the kept decision, which approvals counted can't be told
	// without the reads the merge check makes (who built the pull request,
	// write access, access keys: mergepaceApprovalsOn), and a merge's
	// webhook reads nothing from the code host. A list of every saved
	// approval would name some the rules didn't count (the builder's own),
	// so it is recorded as unknown (#4391).
	return nil, false
}

// reviewerNames are the names in one of mergerule.Facts.Reviewers: a login,
// or a counted session's label ("rev/reviewer (through Mergepace)", names
// joined by ", "), whose words after the names are dropped.
func reviewerNames(label string) []string {
	label, _, _ = strings.Cut(label, " (")
	var out []string
	for _, n := range strings.Split(label, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// mergepaceMerged says whether Mergepace itself merged head of pull request
// pr: it added that commit to the merge queue, which merged it whenever it
// did (the queued mark, or the saved add after a restart or from another
// copy, #4839: taking it out of the queue drops both), or it tried to
// merge that commit within mergeRetryAfter (mergeAllowed marks the try
// before it merges), and the code host didn't refuse it since
// (merge_failed).
func (s *Server) mergepaceMerged(repo string, pr int, head string) bool {
	key := checkKey(repo, pr) + "@" + head
	s.mu.Lock()
	at, ok := s.mergeTried[key]
	_, queued := s.mergeTried[key+mergeQueuedSuffix]
	s.mu.Unlock()
	if queued {
		return true
	}
	if _, saved := s.savedQueued(context.Background(), repo, pr, head); saved {
		return true
	}
	if !ok || s.Now().Sub(at) >= mergeRetryAfter {
		return false
	}
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) {
		if e.Kind == events.MergeFailed && e.PR == pr && !e.At.Before(at) && strings.HasPrefix(e.Detail, head12(head)+" ") {
			return false
		}
	}
	return true
}
