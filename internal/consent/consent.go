// Package consent makes the words of the connector's consent page: what an
// app that signs in may do (#1799), from the tools the sign-in really gives,
// grouped by the server that has them. It names no tool itself.
package consent

import (
	"fmt"
	"strings"
)

// Group is tools that let an app do one thing.
type Group struct {
	// Words are the group's part of the sentence; "" for reads, which
	// "acts as you" already covers.
	Words string
	// Own: Words are a sentence of their own, after the list (a
	// suggestion, never a change).
	Own   bool
	Tools []string
}

// Allows is the consent page's sentence for the tools given, grouped by
// groups, in repos repositories (0: not known). Only groups with a tool
// given are named.
func Allows(groups []Group, tools []string, repos int) string {
	have := map[string]bool{}
	for _, t := range tools {
		have[t] = true
	}
	var does, after []string
	for _, g := range groups {
		if g.Words == "" || !anyOf(have, g.Tools) {
			continue
		}
		if g.Own {
			after = append(after, g.Words)
		} else {
			does = append(does, g.Words)
		}
	}
	out := "It acts as you in Mergepace, " + where(repos)
	if len(does) > 0 {
		out += ": " + joinAnd(does)
	}
	return strings.Join(append([]string{out + "."}, after...), " ")
}

// where says in which repositories, by their number (0: not known).
func where(repos int) string {
	switch {
	case repos == 1:
		return "in the one repository you can open there"
	case repos > 1:
		return fmt.Sprintf("in all %d repositories you can open there", repos)
	}
	return "in every repository you can open there"
}

func anyOf(have map[string]bool, names []string) bool {
	for _, n := range names {
		if have[n] {
			return true
		}
	}
	return false
}

// joinAnd joins parts as "a", "a and b" or "a, b, and c".
func joinAnd(parts []string) string {
	switch len(parts) {
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
}
