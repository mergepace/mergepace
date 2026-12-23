package mergerule

import "slices"

// Found entries (docs/design/ui/README.md, "Lists found in each
// repository"): patterns Mergepace works out from the repository's own files
// and adds to the risky-files list in force. They only ever add, so joining
// them can only make the rules stricter.

// WithFound is p with found joined into the risky-files list in force:
//   - RiskyPaths (task tiers, strong reviews, Overview) lists them after its
//     own;
//   - when the lines read back as the three questions (ReadBack), the "Risky
//     files" line matches them too (the projects design: rules from the three
//     questions use the risky-files list in force), but only when that
//     line's outcome is at least as strict as "Anything else" (p.Default).
//     The questions allow a "Risky files" answer looser than "Anything
//     else" (a reviewer agent for risky files, people for the rest); adding
//     to the line then would loosen the decision for the found files, so
//     they are left out of it, and the "Docs" and "Small change" lines
//     don't decide for them either (Decide): they get "Anything else", the
//     stricter of the two (#1896, #1913). Lines written by hand
//     keep their own patterns: adding to them could loosen a rule (a
//     "touches" line whose outcome is "agent merges").
//
// Patterns the list, or the line, has already (ignoring case) aren't added
// to it again. p is not changed: the lines are copied before the one is added to.
// found nil or empty gives p as it is.
func (p Policy) WithFound(found []string) Policy {
	if len(found) == 0 {
		return p
	}
	// The marker is never a found entry: it isn't a file pattern.
	found = slices.DeleteFunc(slices.Clone(found), func(g string) bool { return g == RiskyMarker })
	_, _, three := ReadBack(p)
	p.Found = append(slices.Clone(p.Found), lacking(p.RiskyPaths(), found)...)
	if !three || !atLeastAsStrict(p.Rules[1].Then, p.Default) {
		return p
	}
	rules := slices.Clone(p.Rules)
	touches := rules[1].When.Touches
	// A line with RiskyMarker already matches the default list (Sensitive):
	// entries it holds aren't added again. Where the list in force is given
	// instead (Facts.RiskyFiles), the found entries are added to that list
	// too (levels.Effective.WithFound), so none is lost.
	rules[1].When.Touches = append(slices.Clone(touches), lacking(withRisky(touches, nil), found)...)
	p.Rules = rules
	return p
}

// lacking is each pattern of more that have lacks, once, ignoring case as
// the rules match.
func lacking(have, more []string) []string {
	seen := make(map[string]bool, len(have)+len(more))
	for _, h := range have {
		seen[fold(h)] = true
	}
	var out []string
	for _, m := range more {
		f := fold(m)
		if m == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, m)
	}
	return out
}

// atLeastAsStrict reports whether a is at least as strict as b, in the Rules
// design's order (Stricter).
func atLeastAsStrict(a, b Outcome) bool {
	a, b = a.normalize(), b.normalize()
	return Stricter(a, b) == a
}
