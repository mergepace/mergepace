package route

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/lease"
)

// MaxClosingRefs is the most refs one pull request's text can name for
// ending tasks (tasks design, "Ending tasks"): the rest are not read.
const MaxClosingRefs = 50

// refMax is the longest ref the reader takes: the built-in list's longest
// (BuiltinRefMax). A longer word is no ref at all, not a cut-off one.
const refMax = BuiltinRefMax

// closingWord finds a closing keyword (tasks design, "Ending tasks":
// close(s/d), fix(es/ed), resolve(s/d) and done, in any case), an optional
// colon and the spaces before the ref. The ref itself is read by
// ClosingRefs, so a ref must end at a word boundary.
var closingWord = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|done)\s*:?\s+`)

// refToken is a ref in any source's form: "#" and digits (GitHub's), or a
// letter then letters, digits, "_" and "-" (the built-in list's, and the
// form of trackers such as "LIN-482").
//
// A third form names the project: a path of two or more names joined by "/",
// then "#" and digits ("group/project#12", "group/sub/project#12"), the
// form of trackers that number issues within a project. It is read like a
// "#" ref, but a number one word of it, and at most qualifiedRefMax long.
var refToken = regexp.MustCompile(`^(?:[A-Za-z0-9_.][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_.-]+)+#[0-9]{1,9}|#[0-9]{1,9}|[A-Za-z][A-Za-z0-9_-]*)`)

// qualifiedRefMax is the longest project-qualified ref the reader takes.
const qualifiedRefMax = 255

// isQualified says whether tok is a project-qualified ref.
func isQualified(tok string) bool { return strings.Contains(tok, "/") }

// ClosingRefs is the refs text says it finishes: a closing keyword
// ("Fixes", "closes:", "Resolved", "Done", any case, optional colon), then
// a ref in any source's form ("#12", "LIN-482", "mp-7f3c1a"), in order,
// without repeats, at most MaxClosingRefs. A ref must be a whole word: one
// that runs on into more of a word ("LIN-482x" is read whole, "#12a" not
// at all), or one with a prefix ("prefix#12"), counts for nothing; punctuation after it ends it ("Fixes #12: the bug",
// "Fixes LIN-482: login", "Fixes #12."; see refEnds). "#" refs are read as
// numbers ("#012" is "#12"), and so is the number of a project-qualified
// ref ("group/project#012" is "group/project#12").
//
// The text is from outside: a ref read here is only a candidate. What a
// merge ends is decided by KnownRefs, which keeps only refs that exist.
func ClosingRefs(text string) []string {
	var out []string
	seen := map[string]bool{}
	for rest := text; len(out) < MaxClosingRefs; {
		m := closingWord.FindStringIndex(rest)
		if m == nil {
			break
		}
		after := rest[m[1]:]
		rest = rest[max(m[1], 1):] // a keyword is never empty, but always move on
		tok := refToken.FindString(after)
		if tok == "" || len(tok) > refMax && !(isQualified(tok) && len(tok) <= qualifiedRefMax) {
			continue
		}
		if !refEnds(tok, after[len(tok):]) {
			continue
		}
		ref := tok
		if tok[0] == '#' {
			n, _ := strconv.Atoi(tok[1:])
			if n <= 0 {
				continue
			}
			ref = "#" + strconv.Itoa(n)
		} else if isQualified(tok) {
			i := strings.LastIndexByte(tok, '#')
			n, _ := strconv.Atoi(tok[i+1:])
			if n <= 0 {
				continue
			}
			ref = tok[:i+1] + strconv.Itoa(n)
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

// refEnds says whether next, the text right after ref, ends it. A "#"
// ref ends as GitHub's always has (the old closing-ref reader's "\b"):
// at anything but an ASCII letter, digit or "_", so "#12: the bug",
// "#12." and "#5-ish" name #12 and #5, and "#12a" nothing. Any other ref
// ends at anything but a word character or a character that joins it to
// more of one ("#", "/", "@", ":"), except a ":" that ends the text or
// comes before a space ("Fixes LIN-482: login"); "mergepace:docs-12"
// stays one word, not a ref.
func refEnds(ref, next string) bool {
	if next == "" {
		return true
	}
	c := next[0]
	if ref[0] == '#' || isQualified(ref) {
		return !asciiWord(c)
	}
	switch {
	case asciiWord(c), c == '-', c == '#', c == '/', c == '@':
		return false
	case c == ':':
		return len(next) == 1 || isSpace(next[1])
	case c >= 0x80: // a letter of another script runs the word on
		return false
	}
	return true
}

func asciiWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// KnownRef is a ref of ClosingRefs that exists in a repository.
type KnownRef struct {
	Ref string
	// Owner is the one enabled task source that owns Ref and has it among
	// its tasks, or nil: a "#" ref (GitHub's, never read here) or a ref
	// only a claim is on.
	Owner TaskSource
	// also are the other sources that have Ref too (a task added to
	// Mergepace's list before its tracker was connected): it ends in each,
	// so it isn't handed out again from there.
	also []TaskSource
	// Claimed says a claim on Ref is in force.
	Claimed bool
}

// KnownRefs keeps, of refs (from ClosingRefs), the ones that exist in repo
// (tasks design, "Ending tasks"), in order: a "#" ref, which GitHub owns,
// as it always has; any other only if an enabled task source owns it and
// has it among its tasks, or a claim on it is in force. So "Fixes the
// login bug" names nothing when no task or claim "the" exists. Only the
// sources that own one of refs are read, each once. An error (the settings
// or a source can't be read) is returned with no refs: nothing is decided
// on half a read. A ConnectedSource that can't be read is passed over for a
// ref another source has, so an outage there never keeps the others' tasks
// open; a ref no other source has may be its own, so that is the error.
func (r *Router) KnownRefs(ctx context.Context, repo string, refs []string) ([]KnownRef, error) {
	var others []string
	for _, ref := range refs {
		if issueNumber(ref) == 0 {
			others = append(others, ref)
		}
	}
	claimed := map[string]bool{}
	owner := map[string]TaskSource{}
	also := map[string][]TaskSource{}
	unread := map[string]error{}
	if len(others) > 0 {
		active, err := r.Leases.ReadActive(repo, r.now())
		if err != nil {
			return nil, err
		}
		for _, l := range active {
			claimed[l.Task] = true
		}
		cfg, err := r.cfg(repo)
		if err != nil {
			return nil, err
		}
		for _, src := range r.taskSources(repo, cfg) {
			var mine []string
			for _, ref := range others {
				if src.Owns(ref) {
					mine = append(mine, ref)
				}
			}
			if len(mine) == 0 {
				continue
			}
			tasks, err := src.Tasks(ctx, repo)
			if _, ok := src.(ConnectedSource); ok && err != nil && ctx.Err() == nil {
				for _, ref := range mine {
					unread[ref] = err
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			has := make(map[string]bool, len(tasks))
			for _, t := range tasks {
				has[t.Ref] = true
			}
			for _, ref := range mine {
				switch {
				case !has[ref]:
				case owner[ref] == nil:
					owner[ref] = src
				default:
					also[ref] = append(also[ref], src)
				}
			}
		}
	}
	for _, ref := range others {
		if err := unread[ref]; err != nil && owner[ref] == nil {
			return nil, err
		}
	}
	var out []KnownRef
	for _, ref := range refs {
		switch {
		case issueNumber(ref) > 0:
			out = append(out, KnownRef{Ref: ref})
		case owner[ref] != nil || claimed[ref]:
			out = append(out, KnownRef{Ref: ref, Owner: owner[ref], also: also[ref], Claimed: claimed[ref]})
		}
	}
	return out, nil
}

// EndMerged ends the tasks a pull request merged into repo's default
// branch names (refs, from ClosingRefs; tasks design, "Ending tasks"):
// for each that exists (KnownRefs), its claims are released as done and
// Done is called on the source that owns it. "#" refs are left alone:
// GitHub closes the issue, and its own issues closed event releases the
// claims (as before), so a "Fixes #7" GitHub links nothing for (in a
// code block or a quote) ends nothing. The caller checks the merge is into
// the default branch and not from a fork. It returns the refs whose claims
// it released; on an error, what was done stays done and the rest can be
// tried again (releasing and Done are both safe to repeat).
func (r *Router) EndMerged(ctx context.Context, repo string, refs []string) ([]string, error) {
	known, err := r.KnownRefs(ctx, repo, refs)
	if err != nil {
		return nil, err
	}
	var released []string
	acted := false
	defer func() {
		if acted {
			r.Invalidate(repo) // a task ended or a claim freed: no older list
		}
	}()
	for _, k := range known {
		if issueNumber(k.Ref) > 0 {
			continue
		}
		if k.Claimed {
			// Its agent is told at its next call that the work merged (#2752).
			n, err := r.Leases.ReleaseTaskEnded(repo, k.Ref, "done", lease.EndPRMerged)
			if err != nil {
				return released, err
			}
			if n > 0 {
				acted = true
				released = append(released, k.Ref)
			}
		}
		if k.Owner != nil {
			acted = true
			var failed error // the first; the task still ends in the sources that answer
			for _, src := range append([]TaskSource{k.Owner}, k.also...) {
				if err := src.Done(ctx, repo, k.Ref); err != nil && failed == nil {
					failed = err
				}
			}
			if failed != nil {
				return released, failed
			}
		}
	}
	return released, nil
}
