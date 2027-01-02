// Package needslist is the one list of what needs a person, with its one
// count. The app bar's pill, Today, Home and the page that lists everything
// waiting all count a List, so no two of them can say a different number.
//
// It holds what was found and adds it up. What is an item, and who may see
// it, is decided where the item is made.
package needslist

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/web/ui"
)

// Item is one thing that needs the person.
type Item struct {
	// ID names the item, the same on every page and at every count.
	ID string
	// Repo is the repository it is in ("owner/name"); "" for a Shared one.
	Repo string
	// Title and Why are plain text; Href is where it is dealt with.
	Title, Why, Href string
	// Shared: it isn't one repository's (the code host's limit, the
	// server's settings), so it counts once for all of them.
	Shared bool
	// Looser is what gets looser by the answer that loosens. Whatever draws
	// the buttons shows these lines first, under "Looser:".
	Looser []string
	// Pill is its kind in a word; Details and Fold are the rest of what it
	// says, folded.
	Pill *ui.Pill
	// Holds is how many tasks and pull requests it holds up (ui.Row.Holds).
	Holds   int
	Details []string
	// First: it comes before every other item (ui.Row.First).
	First bool
	// Asks: it is a question, listed after what holds up work.
	Asks bool
	// Others is who can deal with it when the person can't ("only 1 other
	// person can approve it"): it stands under WaitingTitle and isn't counted.
	Others string
	Fold   *ui.Fold
	// Answers are the answers to a question it asks, before every other
	// button; the recommended one is filled, and then no other button is.
	Answers []*ui.Action
	// Reply is a box for an answer typed in: the question, its files and
	// "Send and let it go on".
	Reply *ui.Reply
	// Do is the main button and Else the other answer, nil without one;
	// More are the answers besides them.
	Do, Else *ui.Action
	More     []*ui.Action

	// repos are the repositories a Shared item is about, in lower case;
	// none when it is about the server.
	repos []string
}

// numbers are the "#70" and punctuation a title has and its reason hasn't.
var numbers = regexp.MustCompile(`[^\pL\pN]*#\d+|[^\pL\pN]+`)

// Reason is Why, or "" when it only says the title again.
func (i Item) Reason() string {
	words := func(s string) string {
		return strings.Join(strings.Fields(strings.ToLower(numbers.ReplaceAllString(s, " "))), " ")
	}
	if words(i.Why) == words(i.Title) {
		return ""
	}
	return i.Why
}

// List is what needs one person, over the repositories it was made for.
type List struct{ Items []Item }

// New is the list of items, in their order. The Shared ones with one ID
// become one item; a Shared item's Repo says which repository it was found
// in, and "" that it is about the server.
func New(items []Item) List {
	l := List{Items: make([]Item, 0, len(items))}
	shared, times := map[string]int{}, map[string]int{}
	for _, it := range items {
		if !it.Shared {
			// Two things that read the same are still two.
			if times[it.ID]++; times[it.ID] > 1 {
				it.ID += "-" + strconv.Itoa(times[it.ID])
			}
			l.Items = append(l.Items, it)
			continue
		}
		at, seen := shared[it.ID]
		if !seen {
			at = len(l.Items)
			shared[it.ID] = at
			l.Items = append(l.Items, it)
			l.Items[at].Repo, l.Items[at].repos = "", nil
		}
		if repo := strings.ToLower(it.Repo); repo != "" && !slices.Contains(l.Items[at].repos, repo) {
			l.Items[at].repos = append(l.Items[at].repos, repo)
		}
	}
	return l
}

// Count is how many things need the person: the number every page shows.
func (l List) Count() int {
	n := 0
	for _, it := range l.Items {
		if it.Others == "" {
			n++
		}
	}
	return n
}

// In is what needs the person in repo, as Today lists it: its own items, and
// the Shared ones about it or about the server.
func (l List) In(repo string) []Item {
	var out []Item
	for _, it := range l.Items {
		if it.in(repo) {
			out = append(out, it)
		}
	}
	return out
}

func (it Item) in(repo string) bool {
	if !it.Shared {
		return strings.EqualFold(it.Repo, repo)
	}
	return it.Server() || slices.Contains(it.repos, strings.ToLower(repo))
}

// Server says it is about the server and not about any repository.
func (it Item) Server() bool { return it.Shared && len(it.repos) == 0 }

// ByRepo is how many items each repository has (in lower case), with the
// Shared ones under "": the numbers add up to Count.
func (l List) ByRepo() map[string]int {
	by := map[string]int{}
	for _, it := range l.Items {
		if it.Others != "" {
			continue
		}
		by[strings.ToLower(it.Repo)]++
	}
	return by
}

// ID makes an item's ID from what tells it apart from the others: letters
// and digits only, so it can go in an address or an element's id.
func ID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// Group is what needs the person in one repository, or, with no Repo, what
// isn't one repository's.
type Group struct {
	// Repo is "owner/name" as the item says it, and Name how the page names
	// it: without its owner where all have one owner.
	Repo, Name string
	Items      []Item
	// Others is set on the last group: what only others can do.
	Others bool
}

// WaitingTitle is the heading over what only others can do.
const WaitingTitle = "Waiting for others"

// Groups are the items by repository: one with security first, then the one
// that holds up the most (then the one with the most items, then as repos
// lists them), and the Shared ones last. Their items add up to Count.
func (l List) Groups(repos []string) []Group {
	var out []Group
	var shared, others []Item
	at, owners := map[string]int{}, map[string]bool{}
	for _, it := range l.Items {
		key := strings.ToLower(it.Repo)
		if it.Others != "" {
			others = append(others, it)
			continue
		}
		if key == "" {
			shared = append(shared, it)
			continue
		}
		i, seen := at[key]
		if !seen {
			i = len(out)
			at[key] = i
			out = append(out, Group{Repo: it.Repo, Name: it.Repo})
			owner, _, _ := strings.Cut(key, "/")
			owners[owner] = true
		}
		out[i].Items = append(out[i].Items, it)
	}
	for i := range out {
		byUrgency(out[i].Items)
	}
	place := func(repo string) int {
		if i := slices.IndexFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) }); i >= 0 {
			return i
		}
		return len(repos)
	}
	slices.SortStableFunc(out, func(a, b Group) int {
		return cmp.Or(before(a.first(), b.first(), a.holds(), b.holds()), len(b.Items)-len(a.Items), place(a.Repo)-place(b.Repo))
	})
	if len(owners) == 1 {
		for i := range out {
			_, out[i].Name, _ = strings.Cut(out[i].Repo, "/")
		}
	}
	if len(shared) > 0 {
		byUrgency(shared)
		out = append(out, Group{Name: "All your repositories", Items: shared})
	}
	if len(others) > 0 {
		out = append(out, Group{Name: WaitingTitle, Items: others, Others: true})
	}
	return out
}

// Loosens is what gets looser by answering, as the shared part
// draws it, without buttons: they are the item's. nil when nothing does.
func (it Item) Loosens() *ui.Looser {
	if len(it.Looser) == 0 {
		return nil
	}
	return &ui.Looser{ID: "looser-" + it.ID, Lines: it.Looser}
}
