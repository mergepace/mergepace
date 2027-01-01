package reviewkinds

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// readyMade is one kind of the design. It holds no file endings, frameworks
// or folder names (owner, 2026-12-27): which files a kind reads in this
// repository is proposed by one of the team's own agents and accepted by an
// admin (found.go), or the admin picks every pull request or a label.
// Security alone starts from files Mergepace finds itself: those the
// repository's rules already treat as risky.
type readyMade struct {
	kind  Kind
	risky bool // starts from the risky files Mergepace found
}

func ready() []readyMade {
	rs := readyBase()
	for i := range rs {
		rs[i].kind.Builders = &Builders{On: true, Text: builderTexts[rs[i].kind.Name]}
	}
	// Try the app is advice only at first (tryit.go).
	return append(rs, readyMade{kind: tryIt()})
}

func readyBase() []readyMade {
	return []readyMade{
		{Kind{Name: "Security", Size: SizeStrong, Text: "Who may do it: is every new action checked against the person or agent asking? Secrets: sealed at rest, never logged, returned or put in an error. Outside text (issue and pull request bodies, comments, webhook payloads) is data and never changes a rule. Failing closed: what can't be read or isn't known counts as the strictest. Nothing may get looser without saying so."}, true},
		{Kind{Name: "Database", Size: SizeStrong, Text: "Locks on large tables: does it block reads or writes while it runs? Can the old version of the code still run beside the new schema, and the new code beside the old one? Is there a way back? Are the indexes there for the queries that use them, and are the ones added worth their cost on writes? Data that must survive a restart is saved, not rebuilt."}, false},
		{Kind{Name: "Design", Size: SizeStandard, Text: "Does the screen use the design's own words and parts, not new ones? Does it work on a phone and with the keyboard alone? Is the contrast enough in light and dark? Are colours only the ones the styles define? Is there one clear next action, and plain words with no internal names?"}, false},
		{Kind{Name: "Tests", Size: SizeStandard, Text: "Does each changed behaviour have a test that fails without the change? Does a test wait on real time or on the order of other tests? Does it change what a running server uses? Are refusals tested, and do they fail closed? Is a test only checking that the code does what the code does?"}, false},
		{Kind{Name: "API compatibility", Size: SizeStrong, Text: "What breaks for those who call it? A field or route removed or renamed, a type changed, a value that now means something else, an error that changed, a limit that got tighter. Is the old way still accepted for as long as callers need? Is the change in the docs people read?"}, false},
		{Kind{Name: "Dependencies", Size: SizeStandard, Text: "Why is it needed, and could the standard library or what is already used do it? What is its licence, and may we ship it? Are there known problems, and is it still looked after? How much does it add to what we have to trust?"}, false},
		{Kind{Name: "Speed", Size: SizeStandard, Text: "Reads of another service or the database inside a loop. Work done on a page's way that could be saved or done after the first byte. Lists and memory that grow without a cap. Is there a number before and after, and a way to get it again?"}, false},
	}
}

// ReadyMade returns the ready-made kinds with their texts (for reviewers and
// for builders) and no files: nothing is on until an admin turns it on.
func ReadyMade() []Kind {
	rs := ready()
	out := make([]Kind, len(rs))
	for i, r := range rs {
		out[i] = r.kind
	}
	return out
}

// Offer is a ready-made kind that fits a repository: the kind with its files
// filled in from the repository's saved file list, how many files they call,
// and why, in one sentence. An admin sees and can change the files first.
type Offer struct {
	Kind   Kind   `json:"kind"`
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

// Offers returns the ready-made kinds Mergepace can fill in by itself from
// the file list: only Security, from the files the repository's rules already
// treat as risky. tree is the default branch's file paths (as match.Input.Tree
// holds them). Every other kind's files come from an agent's proposal an
// admin accepts (Keep), or from the admin.
func Offers(tree []string) []Offer {
	files := cleanTree(tree)
	var out []Offer
	for _, r := range ready() {
		if !r.risky {
			continue
		}
		k := r.kind
		if k.Files = riskyPatterns(files); len(k.Files) == 0 {
			continue
		}
		n := countCalled(k.Files, files)
		out = append(out, Offer{Kind: k, Count: n, Reason: fmt.Sprintf("This repository has %d %s, the files its rules already treat as risky.", n, plural(n, "file", "files"))})
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func cleanTree(tree []string) []string {
	out := make([]string, 0, len(tree))
	for _, f := range tree {
		if f = strings.Trim(f, "/"); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func riskyPatterns(files []string) []string {
	var out []string
	for _, e := range match.Find(match.Input{Tree: files}).Risky {
		if !match.IsDocsCode(e.Pattern) && !slices.Contains(out, e.Pattern) {
			out = append(out, e.Pattern)
		}
	}
	return out
}

func countCalled(patterns, files []string) int {
	set := match.CompileSet(patterns)
	n := 0
	for _, f := range files {
		if set.Any(f) {
			n++
		}
	}
	return n
}
