package agentrules

import (
	"fmt"
	"slices"

	"github.com/mergepace/mergepace/internal/principles"
)

// Looser lists, as "Looser:" lines, every change from old to new (the same
// level's blocks and stricter overrides, before and after a save) that
// could let a pull request pass that failed before (design, "What a
// principle is"): a move down the "when it fails" order; removing a check,
// or a principle that isn't Advise; narrowing applies to or adding except
// in; raising max_lines or max_files; changing an adds_pattern text; adding
// a test pattern or a docs path, or removing a code pattern; adding an
// only_in entry or removing a touches entry; removing (or easing) a
// stricter override; any change to a reviewer-checked principle's text.
// Principles are matched by id; one whose id is gone counts as removed.
// A principle at Advise before can't loosen anything: nothing failed. nil
// when nothing gets looser.
func Looser(old, new Level) []string {
	var out []string
	byID := map[string]Block{}
	for _, b := range new.Blocks {
		if b.IsPrinciple() && b.ID != "" {
			if _, dup := byID[b.ID]; !dup {
				byID[b.ID] = b
			}
		}
	}
	for _, o := range old.Blocks {
		if !o.IsPrinciple() || o.Fails() == Advise {
			continue
		}
		name := principleName(old.From.Level, o)
		n, ok := byID[o.ID]
		if o.ID == "" || !ok || !n.IsPrinciple() {
			out = append(out, fmt.Sprintf("Looser: %s is removed.", name))
			continue
		}
		out = append(out, principleLooser(name, o, n)...)
	}
	newOverride := map[string]string{}
	for _, o := range new.Overrides {
		if w, seen := newOverride[o.Principle]; !seen || Strictness(o.WhenFails) > Strictness(w) {
			newOverride[o.Principle] = o.WhenFails
		}
	}
	for _, o := range old.Overrides {
		w, ok := newOverride[o.Principle]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("Looser: the stricter override of %s (%s) is removed.", o.Principle, WhenFailsName(o.WhenFails)))
		case Strictness(w) < Strictness(o.WhenFails):
			out = append(out, fmt.Sprintf("Looser: the stricter override of %s goes from %s to %s.", o.Principle, WhenFailsName(o.WhenFails), WhenFailsName(w)))
		}
	}
	return out
}

// principleName is how a Looser line names a principle: its full id and
// title, or its title alone when it has no id.
func principleName(level string, b Block) string {
	if id := PrincipleID(level, b.ID); id != "" {
		return fmt.Sprintf("%s %q", id, clip(b.Title))
	}
	return fmt.Sprintf("the principle %q", clip(b.Title))
}

// principleLooser lists what makes n looser than o, the same principle.
func principleLooser(name string, o, n Block) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, "Looser: "+name+" "+fmt.Sprintf(format, args...))
	}
	if Strictness(n.Fails()) < Strictness(o.Fails()) {
		add("goes from %s to %s.", WhenFailsName(o.Fails()), WhenFailsName(n.Fails()))
	}
	if o.RuleChecked() && !n.RuleChecked() {
		add("is no longer checked by a rule.")
	}
	if o.ReviewerChecked() {
		switch {
		case !n.ReviewerChecked():
			add("is no longer checked by the reviewer.")
		case o.Text != n.Text:
			add("has new text for the reviewer to check.")
		case forReviewers(o.Roles) && !forReviewers(n.Roles):
			add("is no longer sent to reviewers.")
		}
	}
	if narrower(o.AppliesTo, n.AppliesTo) {
		add("looks at fewer files (applies to).")
	}
	if added(o.ExceptIn, n.ExceptIn) {
		add("skips more files (except in).")
	}
	if o.RuleChecked() && n.RuleChecked() {
		for _, line := range checkLooser(o.Check, n.Check) {
			add("%s", line)
		}
	}
	return out
}

// forReviewers is whether a block with roles is sent to reviewers.
func forReviewers(roles []string) bool {
	return len(roles) == 0 || slices.Contains(roles, RoleReviewer)
}

// narrower is whether the files looked at could be fewer: every file
// before (empty) and a list now, or a pattern removed from the list.
func narrower(old, new []string) bool {
	if len(new) == 0 {
		return false
	}
	if len(old) == 0 {
		return true
	}
	return removed(old, new)
}

// added is whether new has a pattern old hasn't.
func added(old, new []string) bool {
	for _, p := range new {
		if !slices.Contains(old, p) {
			return true
		}
	}
	return false
}

// removed is whether old has a pattern new hasn't.
func removed(old, new []string) bool { return added(new, old) }

// checkLooser lists what makes rule check n looser than o (each line
// finishes "Looser: <principle> "). A check that can't be read (nil) counts
// as the strictest before and as removed after.
func checkLooser(o, n *principles.Check) []string {
	switch {
	case o == nil:
		if n == nil {
			return nil
		}
		return []string{"has a different rule check now."}
	case n == nil:
		return []string{"is no longer checked by a rule."}
	case o.Kind != n.Kind:
		return []string{fmt.Sprintf("checks %s now instead of %s.", n.Kind, o.Kind)}
	}
	var out []string
	switch o.Kind {
	case principles.MaxLines:
		if n.Max > o.Max {
			out = append(out, fmt.Sprintf("allows more lines (%d, was %d).", n.Max, o.Max))
		}
	case principles.MaxFiles:
		if n.Max > o.Max {
			out = append(out, fmt.Sprintf("allows more files (%d, was %d).", n.Max, o.Max))
		}
	case principles.AddsPattern:
		// The text isn't quoted: a person may have written part of a
		// secret to look for.
		if n.Pattern != o.Pattern || n.Regexp != o.Regexp {
			out = append(out, "looks for different text in added lines.")
		}
	case principles.CodeWithoutTests:
		var oCode, oTest, nCode, nTest []string
		for _, p := range o.Pairs {
			oCode, oTest = append(oCode, p.Code), append(oTest, p.Test)
		}
		for _, p := range n.Pairs {
			nCode, nTest = append(nCode, p.Code), append(nTest, p.Test)
		}
		if added(oTest, nTest) {
			out = append(out, "counts more files as tests.")
		}
		if removed(oCode, nCode) {
			out = append(out, "counts fewer files as code.")
		}
	case principles.CodeWithoutDocs:
		if added(o.Paths, n.Paths) {
			out = append(out, "counts more files as docs.")
		}
	case principles.OnlyIn:
		if added(o.Paths, n.Paths) {
			out = append(out, "allows changes in more places (only_in).")
		}
	case principles.Touches:
		if removed(o.Paths, n.Paths) {
			out = append(out, "watches fewer files (touches).")
		}
	}
	// A check's own applies to and except in aren't used (the
	// principle's are), but compare them too, in case.
	if narrower(o.AppliesTo, n.AppliesTo) || added(o.ExceptIn, n.ExceptIn) {
		out = append(out, "has a rule check that looks at fewer files.")
	}
	return out
}

// ReferencesLooser lists, as "Looser:" lines, every change from old to new
// (one level's references, before and after a save) that has agents read
// less of what that level marks must-read (docs/design/mustread/README.md,
// "What a person sees"): a mark taken off, or a marked reference removed;
// fewer roles or fewer files it is for. Marking one, or marking more, is
// never looser. where names the level, as a message says it ("this
// repository", "organization fabrikam"). nil when nothing gets looser.
func ReferencesLooser(where string, old, new []Reference) []string {
	now := map[string]Reference{}
	for _, r := range CleanReferences(new) {
		if _, dup := now[r.Key()]; !dup {
			now[r.Key()] = r
		}
	}
	var out []string
	for _, o := range CleanReferences(old) {
		if !o.MustRead {
			continue
		}
		name := fmt.Sprintf("%q (%s)", clip(o.Title), where)
		n, ok := now[o.Key()]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("Looser: agents no longer must read %s: it is removed.", name))
			continue
		case !n.MustRead:
			out = append(out, fmt.Sprintf("Looser: agents no longer must read %s: the mark is off.", name))
			continue
		}
		if narrower(o.Roles, n.Roles) {
			out = append(out, fmt.Sprintf("Looser: %s must be read by fewer roles.", name))
		}
		if narrower(o.Files, n.Files) {
			out = append(out, fmt.Sprintf("Looser: %s must be read on fewer tasks (files).", name))
		}
	}
	return out
}
