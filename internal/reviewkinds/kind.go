// Package reviewkinds says what a kind of reviewer is, which kinds a list of
// changed files calls, which ready-made kinds fit a repository, and whether
// an approval still covers a kind (docs/design/kinds/README.md). Facts in,
// answer out: no server, database or call to another service.
package reviewkinds

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/match"
)

// Limits from the design.
const (
	MaxKinds     = 8    // most kinds for one repository
	MaxTextLen   = 1500 // most characters in what a kind looks for
	MaxNameLen   = 60
	MaxConnLen   = 100 // most characters in a connection's name
	MaxForTask   = 3   // most kinds given with one task
	SizeStandard = "standard"
	SizeStrong   = "strong"
)

// Kind is one way to review. It is not a role: it may do what a reviewer may
// do and nothing else.
type Kind struct {
	Name   string   `json:"name" yaml:"name"`
	Files  []string `json:"files,omitempty" yaml:"files,omitempty"`   // patterns that call it
	Labels []string `json:"labels,omitempty" yaml:"labels,omitempty"` // pull request labels that call it
	Text   string   `json:"text" yaml:"text"`                         // what it looks for
	Size   string   `json:"size" yaml:"size"`                         // SizeStandard or SizeStrong
	Advice bool     `json:"advice,omitempty" yaml:"advice,omitempty"` // advice only; false means needed
	// NoReview leaves the reviewer half off: the kind says something to
	// builders only (Bug fix, Clean-up). Then Text and Size may stay empty.
	NoReview bool `json:"no_review,omitempty" yaml:"no_review,omitempty"`
	// Builders is what builders are told. nil reads as reviewers only, so a
	// record saved before this half existed keeps working.
	Builders *Builders `json:"builders,omitempty" yaml:"builders,omitempty"`
}

// Needed reports whether the kind's approval is needed (the default). A kind
// that doesn't review is never needed.
func (k Kind) Needed() bool { return !k.Advice && !k.NoReview }

// EveryPull is the file pattern saved for a kind an admin has called on
// every pull request (owner, 2026-12-27).
const EveryPull = "**"

// Every reports whether k is called on every pull request.
func (k Kind) Every() bool { return slices.Contains(k.Files, EveryPull) }

// Validate says what is wrong with k, in plain words, or returns nil.
func (k Kind) Validate() error {
	name := strings.TrimSpace(k.Name)
	switch {
	case name == "":
		return fmt.Errorf("A kind needs a name. Give it one.")
	case utf8.RuneCountInString(name) > MaxNameLen:
		return fmt.Errorf("The name %q is longer than %d characters. Shorten it.", name, MaxNameLen)
	case k.NoReview && (k.Builders == nil || !k.Builders.On):
		return fmt.Errorf("%s says nothing to reviewers, so it must tell builders something. Turn that on or remove the kind.", name)
	case !k.NoReview && strings.TrimSpace(k.Text) == "":
		return fmt.Errorf("%s needs a text saying what it looks for. Write one.", name)
	case utf8.RuneCountInString(k.Text) > MaxTextLen:
		return fmt.Errorf("The text of %s is longer than %d characters. Shorten it.", name, MaxTextLen)
	case !k.NoReview && k.Size != SizeStandard && k.Size != SizeStrong:
		return fmt.Errorf("%s needs a size, standard or strong. Pick one.", name)
	case len(k.Files) == 0 && len(k.Labels) == 0:
		return fmt.Errorf("%s needs files or labels that call it, or it never reads anything. Add some.", name)
	}
	for _, p := range k.Files {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("%s has an empty file pattern. Remove it.", name)
		}
	}
	for _, l := range k.Labels {
		if strings.TrimSpace(l) == "" {
			return fmt.Errorf("%s has an empty label. Remove it.", name)
		}
	}
	return k.Builders.validate(name)
}

// Version is a short hash of what k asks of its reviewer: its text, the
// files and labels that call it, and its size. It changes whenever one of
// them does, so an approval can record which version of its kind it was
// given for (#1235). The order of files and labels, their repeats, and what
// k tells builders don't count.
func (k Kind) Version() string {
	list := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, s := range in {
			out = append(out, strings.TrimSpace(s))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	b, _ := json.Marshal([]any{strings.TrimSpace(k.Text), list(k.Files), list(k.Labels), k.Size})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// ValidateList checks every kind and the list: at most MaxKinds, no name twice.
func ValidateList(ks []Kind) error {
	if len(ks) > MaxKinds {
		return fmt.Errorf("A repository can have at most %d kinds of reviewers, and this has %d. Remove some.", MaxKinds, len(ks))
	}
	seen := map[string]bool{}
	for _, k := range ks {
		if err := k.Validate(); err != nil {
			return err
		}
		key := strings.ToLower(strings.TrimSpace(k.Name))
		if seen[key] {
			return fmt.Errorf("Two kinds are called %s. Rename one.", k.Name)
		}
		seen[key] = true
	}
	return nil
}

func (k Kind) callsFile(set match.Set, p string) bool { return set.Any(strings.Trim(p, "/")) }

// Changes is what a pull request changed, as far as it is known.
type Changes struct {
	Files  []string
	Labels []string
	// Whole is true only when Files is the complete list. A host that stops
	// at some number of files, or a read that failed, leaves it false.
	Whole bool
}

// Called returns the kinds the change calls, in the order of ks. A list that
// isn't whole calls every needed kind (fail closed); advice-only kinds are
// then called only by what is known. No model is asked.
func Called(ks []Kind, c Changes) []Kind {
	var out []Kind
	for _, k := range ks {
		if k.NoReview {
			continue
		}
		if (!c.Whole && k.Needed()) || k.calledBy(c) {
			out = append(out, k)
		}
	}
	return out
}

func (k Kind) calledBy(c Changes) bool {
	set := match.CompileFolders(k.Files)
	for _, f := range c.Files {
		if len(set) > 0 && k.callsFile(set, f) {
			return true
		}
	}
	for _, l := range c.Labels {
		for _, kl := range k.Labels {
			if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(kl)) {
				return true
			}
		}
	}
	return false
}

// Covers reports whether an approval a kind gave still stands after a new
// commit: only when the files changed since it approved are known (known is
// true) and none of them is one of the kind's own. Labels can't be told from
// files, so a kind called by labels alone is covered only when nothing
// changed. Can't tell means no.
func Covers(k Kind, changedSince []string, known bool) bool {
	if !known {
		return false
	}
	if len(changedSince) == 0 {
		return true
	}
	if len(k.Files) == 0 {
		return false
	}
	set := match.CompileFolders(k.Files)
	for _, f := range changedSince {
		if k.callsFile(set, f) {
			return false
		}
	}
	return true
}
