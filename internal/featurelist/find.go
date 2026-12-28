package featurelist

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// findMax is how many features Find answers with.
const findMax = 5

// wordsMax is how many words of a search count: nobody types more.
const wordsMax = 12

// What a word of the search is worth where it is found: whole, or as the
// start of a longer word (which is how it is found while it is typed).
const (
	inName, startsName   = 3.0, 2.0
	inWords, startsWords = 2.5, 1.5
	inLine, startsLine   = 1.0, 0.5
	inAsks               = 0.8 // a question or choice of its panel
)

const (
	// rareWeight and defaultWeight put a value few people change, and one of
	// many things (a rule, a task), a little under the features, and a workspace's default under the repository's own.
	rareWeight, defaultWeight = 0.72, 0.85
	// nameBonus is for a name typed whole: "How you sign in" comes before
	// "Sign in with your company" for sign-in.
	nameBonus = 0.3
	// findLeast is the least a feature needs: one word that only every
	// other feature has isn't worth an answer.
	findLeast = 1.5
)

// Find is what somebody means by q: the features may allows (nil for all),
// the best first, at most findMax; none when nothing fits. It reads the list
// only: nothing is asked of a model or another service.
func Find(q string, may func(Feature) bool) []Feature { return Names{}.Find(q, may) }

// Find is Find with the names of this server put in, so that its code host
// and task tools are found by name too.
func (n Names) Find(q string, may func(Feature) bool) []Feature {
	asked := wordsOf(q)
	asked = asked[:min(wordsMax, len(asked))]
	if len(asked) == 0 {
		return nil
	}
	list := indexed(n)
	for i, w := range asked {
		asked[i] = list.meant(w)
	}
	// Words no feature has say the search may be about something else: one word
	// found in passing (a feature's line or a choice), or one found while most
	// aren't known, is then a guess, and a guess is worse than none.
	unknown, worth := 0, make([]float64, len(asked))
	for i, w := range asked {
		if worth[i] = list.worth(w); worth[i] == 0 {
			unknown++
		}
	}
	type hit struct {
		f     Feature
		score float64
	}
	var hits []hit
	for _, e := range list {
		if may != nil && !may(e.f) {
			continue
		}
		score, has, best := 0.0, 0, 0.0
		for i, w := range asked {
			m := e.match(w)
			score += worth[i] * m
			best = max(best, m)
			if m > 0 {
				has++
			}
		}
		if has == 1 && (best < inWords && unknown > 0 || unknown > 1 && 2*unknown > len(asked)) {
			continue
		}
		score *= 1 + nameBonus*e.named(asked)
		if e.f.Of != "" || e.f.Each {
			score *= rareWeight
		} else if e.f.Page == Defaults {
			score *= defaultWeight
		}
		if score >= findLeast {
			hits = append(hits, hit{e.f, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	var out []Feature
	for _, h := range hits[:min(findMax, len(hits))] {
		out = append(out, h.f)
	}
	return out
}

// entry is a feature with its texts as words.
type entry struct {
	f                       Feature
	open                    bool // a text leaves a name to put in (Names)
	name, words, line, asks []string
}

type index []entry

// plain is the list as words with no names put in, made once: the list never
// changes while the server runs.
var plain = sync.OnceValue(func() index {
	out := make(index, 0, len(all))
	for _, f := range all {
		out = append(out, entryOf(f, Names{}))
	}
	return out
})

// indexed is the list with n's names: only the few features that leave a name
// open are read again.
func indexed(n Names) index {
	out := slices.Clone(plain())
	for i, f := range all {
		if out[i].open {
			out[i] = entryOf(f, n)
		}
	}
	return out
}

func entryOf(f Feature, n Names) entry {
	var asks []string
	open := strings.Contains(f.Name+f.Line+f.About+f.Cost+f.Needs+strings.Join(f.Words, ""), "{")
	f = f.For(n)
	for _, a := range f.Asks {
		asks = append(asks, a.Text)
		for _, c := range a.Choices {
			asks = append(asks, c.Name)
		}
	}
	return entry{f: f, open: open, name: wordsOf(f.Name), words: wordsOf(strings.Join(f.Words, " ")), line: wordsOf(f.Line), asks: wordsOf(strings.Join(asks, " "))}
}

// match is what the word w is worth in e, 0 when it isn't there.
func (e entry) match(w string) float64 {
	best := 0.0
	for _, in := range []struct {
		words         []string
		whole, starts float64
	}{{e.name, inName, startsName}, {e.words, inWords, startsWords}, {e.line, inLine, startsLine}, {e.asks, inAsks, 0}} {
		for _, have := range in.words {
			switch {
			case have == w:
				best = max(best, in.whole)
			case len(w) > 2 && strings.HasPrefix(have, w):
				best = max(best, in.starts)
			}
		}
	}
	return best
}

// named is the part of e's name that asked has, from 0 to 1.
func (e entry) named(asked []string) float64 {
	n := 0
	for _, w := range e.name {
		if slices.Contains(asked, w) {
			n++
		}
	}
	return float64(n) / float64(max(1, len(e.name)))
}

// meant is w, or when no feature has it the word of the list it is one slip
// away from: a letter too many, too few, wrong or swapped. A short word has
// too many neighbours to guess.
func (x index) meant(w string) string {
	if len(w) < 5 || x.worth(w) > 0 {
		return w
	}
	for _, e := range x {
		for _, list := range [][]string{e.name, e.words, e.line} {
			for _, have := range list {
				if len(have) >= 5 && oneSlip(w, have) {
					return have
				}
			}
		}
	}
	return w
}

// oneSlip says a and b differ by one letter, or by two that changed places.
func oneSlip(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return a[i:] == b[i+1:]
	}
	if i == len(a) || a[i+1:] == b[i+1:] {
		return true
	}
	return i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
}

// worth is how much w says: a word many features share ("agent", "merge")
// says little, a rare one a lot.
func (x index) worth(w string) float64 {
	n := 0
	for _, e := range x {
		if e.match(w) > 0 {
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return math.Log(1 + float64(len(x))/float64(n))
}

// smallWords say nothing about what is looked for, as stems.
var smallWords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields("a an the this that these those only just please where to how what do does did dont doesnt i im me my we our us you your is are am was were be been in on of for with when from it its and or not cant can could should would will want have has make sure find out get got set someone something") {
		out[stem(w)] = true
	}
	return out
}()

// wordsOf are the words of s to compare: lower case, without small words,
// each as its stem, once.
func wordsOf(s string) []string {
	var out []string
	s = strings.NewReplacer("'", "", "’", "").Replace(strings.ToLower(s))
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if w = stem(w); !smallWords[w] && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// irregular are the words whose forms no ending tells, and a few that would
// lose too much.
var irregular = func() map[string]string {
	out := map[string]string{}
	for _, l := range []string{"setting settings", "write writes writing wrote written", "break breaks breaking broke broken", "leave leaves leaving left", "send sends sending sent",
		"tell tells telling told", "keep keeps keeping kept", "run runs running ran", "choose chooses choosing chose chosen", "pay pays paying paid", "person persons people", "begin begins beginning began begun"} {
		forms := strings.Fields(l)
		for _, f := range forms {
			out[f] = forms[0]
		}
	}
	return out
}()

// stem takes the endings off that change a word but not what is looked for:
// merge, merges, merged and merging are one word, and so are policy and
// policies, run and running, approve and approval.
func stem(w string) string {
	if one, ok := irregular[w]; ok {
		return one
	}
	const least = 3 // letters that stay, so that "used" is not "u"
	cut := func(end string) bool {
		if !strings.HasSuffix(w, end) || len(w)-len(end) < least {
			return false
		}
		w = strings.TrimSuffix(w, end)
		return true
	}
	if strings.HasSuffix(w, "ies") && len(w) > 4 {
		w = strings.TrimSuffix(w, "ies") + "y"
	} else if !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") {
		cut("s")
	}
	if cut("ing") || cut("ed") {
		if n := len(w); n > least && w[n-1] == w[n-2] && !strings.ContainsRune("lsz", rune(w[n-1])) {
			w = w[:n-1] // running, stopped
		}
	} else {
		cut("al")
	}
	cut("e")
	return w
}
