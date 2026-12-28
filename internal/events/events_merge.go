package events

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Merge is a MergeRecorded event's facts.
type Merge struct {
	// Head is the merged head commit, short (up to 7 hexadecimal
	// characters); "" when it isn't known.
	Head string
	// By is who merged it: MergedByMergepace, MergedByAgent or
	// MergedByPerson; "" when it isn't known.
	By string
	// ByLabel: Mergepace merged it with the landing label on it
	// (merging.land_label, #1563).
	ByLabel bool
	// Approvals are the logins (or agent names) whose approvals counted
	// for Head; ApprovalsKnown is false when they can't be read. More
	// than mergeApprovalsMax are kept as the first ones and MoreApprovals.
	Approvals      []string
	MoreApprovals  int
	ApprovalsKnown bool
	// Rule is the rule that allowed the merge, in plain words; "" when it
	// isn't known.
	Rule string
}

// MergedBy words of a MergeRecorded Detail. Funcs, not consts, so they
// aren't taken for kinds.
func MergedByMergepace() string { return "mergepace" }
func MergedByAgent() string     { return "agent" }
func MergedByPerson() string    { return "person" }

// mergedByLabel is how a MergeRecorded Detail writes a merge by Mergepace
// with ByLabel.
func mergedByLabel() string { return MergedByMergepace() + "+label" }

// mergeUnknown is a MergeRecorded field Mergepace couldn't read.
func mergeUnknown() string { return "unknown" }

// mergeNone is a MergeRecorded's approvals when none counted.
func mergeNone() string { return "none" }

// mergeApprovalsMax bounds the approvals named in a MergeRecorded Detail;
// mergeNameMax each name, so a Detail always fits what an event keeps
// (300 bytes) with room for the rule.
const (
	mergeApprovalsMax = 5
	mergeNameMax      = 40
	mergeRuleMin      = 60
)

// mergeName says whether name may be kept as an approval's name: a login
// or an agent name ("octo/reviewer-1"), letters, digits and - _ . / [ ]
// only. Anything else is written as unknown.
func mergeName(name string) bool {
	if name == "" || len(name) > mergeNameMax {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_./[]", c)) {
			return false
		}
	}
	return true
}

// mergeShortName is name as a MergeRecorded Detail keeps it. An agent
// name started through a launcher ("octo/reviewer-a@l-2c9f…-s-b42e…")
// drops its launcher suffix after "@" ("octo/reviewer-a"); an agent name
// still longer than mergeNameMax keeps only its login, before "/" (the
// approver the design names). A plain login is kept as it is, "@" and all,
// so mergeName refuses it rather than shortening it into another login.
func mergeShortName(name string) string {
	name = strings.TrimSpace(name)
	login, agent, ok := strings.Cut(name, "/")
	if !ok || login == "" || strings.Contains(login, "@") {
		return name
	}
	if short, _, cut := strings.Cut(agent, "@"); cut && short != "" {
		name = login + "/" + short
	}
	if len(name) > mergeNameMax {
		return login
	}
	return name
}

// mergeHead is sha cut to 7 characters when it is a commit's hexadecimal
// name (at least 4 characters, as git shortens one), "" otherwise.
func mergeHead(sha string) string {
	if len(sha) < 4 {
		return ""
	}
	for _, c := range sha {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return ""
		}
	}
	return strings.ToLower(sha[:min(len(sha), 7)])
}

// MergeDetail is a MergeRecorded event's Detail: the head ("unknown"
// when not known), who merged it (mergepace, mergepace+label, agent, person
// or unknown),
// the approvals ("none", "unknown", or names joined by commas, then
// "+N" for more), and the rule on one line, cut to fit with "…"
// ("unknown" when not known). Names that can't be kept as they are
// (mergeName, after mergeShortName) are written as unknown.
func MergeDetail(m Merge) string {
	head := mergeHead(m.Head)
	if head == "" {
		head = mergeUnknown()
	}
	by := m.By
	switch by {
	case MergedByMergepace():
		if m.ByLabel {
			by = mergedByLabel()
		}
	case MergedByAgent(), MergedByPerson():
	default:
		by = mergeUnknown()
	}
	approvals := mergeUnknown()
	if m.ApprovalsKnown {
		var names []string
		more := max(m.MoreApprovals, 0)
		for _, n := range m.Approvals {
			if n = mergeShortName(n); !mergeName(n) {
				n = mergeUnknown() // each one counts: never merged with another
			} else if slices.Contains(names, n) {
				continue
			}
			if len(names) == mergeApprovalsMax {
				more++
				continue
			}
			names = append(names, n)
		}
		approvals = strings.Join(names, ",")
		if more > 0 {
			if approvals != "" {
				approvals += ","
			}
			approvals += "+" + strconv.Itoa(more)
		}
		if approvals == "" {
			approvals = mergeNone()
		}
	}
	rule := strings.Join(strings.Fields(m.Rule), " ")
	if rule == "" {
		rule = mergeUnknown()
	}
	head = head + " " + by + " " + approvals + " "
	if room := max(300-len(head), mergeRuleMin); len(rule) > room {
		cut := room - len("…")
		for cut > 0 && !utf8.RuneStart(rule[cut]) {
			cut--
		}
		rule = rule[:cut] + "…"
	}
	return head + rule
}

// MergeDeletedName is the name a MergeRecorded Detail keeps in place of a
// deleted account's login in its approvals ("Delete my account", #4390).
// "a deleted account" has spaces, which the Detail's format can't hold;
// this is a valid name no login on the code host can be (logins have no
// "_").
func MergeDeletedName() string { return "deleted_account" }

// RenameMergeApprovals is a MergeRecorded Detail with login (any case) in
// its approvals, or "<login>/<agent>" (an agent name of theirs), written
// as MergeDeletedName, and whether anything changed. A login that only
// contains login as a part is left alone, and so is the rest of the
// Detail. The format stays this file's: only the approvals field is
// rewritten.
func RenameMergeApprovals(detail, login string) (string, bool) {
	login = strings.TrimSpace(login)
	f := strings.SplitN(detail, " ", 4)
	if login == "" || len(f) < 4 || f[2] == mergeUnknown() || f[2] == mergeNone() {
		return detail, false
	}
	names := strings.Split(f[2], ",")
	changed := false
	for i, n := range names {
		if strings.EqualFold(n, login) ||
			(len(n) > len(login) && n[len(login)] == '/' && strings.EqualFold(n[:len(login)], login)) {
			names[i] = MergeDeletedName()
			changed = true
		}
	}
	if !changed {
		return detail, false
	}
	f[2] = strings.Join(names, ",")
	return strings.Join(f, " "), true
}

// ParseMerge reads MergeDetail's text back. A field it can't read is left
// as not known.
func ParseMerge(detail string) Merge {
	var m Merge
	f := strings.SplitN(detail, " ", 4)
	if len(f) < 4 {
		return m
	}
	if h := mergeHead(f[0]); h == f[0] {
		m.Head = h
	}
	switch f[1] {
	case MergedByMergepace(), MergedByAgent(), MergedByPerson():
		m.By = f[1]
	case mergedByLabel():
		m.By, m.ByLabel = MergedByMergepace(), true
	}
	switch f[2] {
	case mergeUnknown():
	case mergeNone():
		m.ApprovalsKnown = true
	default:
		m.ApprovalsKnown = true
		for _, n := range strings.Split(f[2], ",") {
			if more, ok := strings.CutPrefix(n, "+"); ok {
				if k, err := strconv.Atoi(more); err == nil && k > 0 {
					m.MoreApprovals = k
					continue
				}
			}
			if !mergeName(n) {
				n = mergeUnknown()
			}
			m.Approvals = append(m.Approvals, n)
		}
	}
	if f[3] != mergeUnknown() {
		m.Rule = f[3]
	}
	return m
}
