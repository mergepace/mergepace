package docconnect

// What Settings › Workspace › Documents (#1141; docs/design/access,
// "Connections" and "Screens") and the Rules pages show of the workspace's
// connections, worked out from a source's Spec and what is saved: nothing
// here reads another service, and nothing names a source.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// PublicLine is what the repository list says of a repository that can't
// be picked: it is public, or Mergepace doesn't know it is private (fail
// closed).
const PublicLine = "Public, so it never gets private pages"

// AskAdmin is what the Rules pages say to someone who can't connect a
// source.
const AskAdmin = "Ask an admin of the workspace."

// State is a connection's row line on Settings › Workspace: not connected,
// or what it reaches, how many repositories it serves and when it was
// last used. when writes a time for the page.
func State(spec integration.Spec, c *store.Connection, when func(time.Time) string) string {
	if c == nil {
		return "Not connected."
	}
	var parts []string
	for _, o := range spec.Scope {
		if v := listWords(c.Scope[o.Key]); v != "" {
			parts = append(parts, o.Label+": "+v)
		}
	}
	switch n := len(c.MayServe); n {
	case 0:
		parts = append(parts, "no repository may use it yet")
	case 1:
		parts = append(parts, "1 repository may use it")
	default:
		parts = append(parts, fmt.Sprintf("%d repositories may use it", n))
	}
	if c.LastUsed != nil {
		parts = append(parts, "last used "+when(*c.LastUsed))
	} else {
		parts = append(parts, "not used yet")
	}
	line := "Connected. " + strings.Join(parts, " · ") + "."
	switch {
	case c.Left():
		line += " " + LeftLine(leftName(*c), when(*c.SignerLeftAt))
	case c.SealedSecret == nil:
		line += " Nothing is read until its secret is saved."
	case c.Refused():
		line += " " + RefusedLine(when(*c.RefusedAt)) + " Change it to sign in again."
	}
	return line
}

// listWords is a list option's entries (one per line) as words.
func listWords(v string) string {
	var out []string
	for _, l := range strings.Split(v, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, ", ")
}

// Secrets are the lines of a connection's secrets: "Saved", with who saved
// it and when, or not saved. A secret is never shown again.
func Secrets(spec integration.Spec, c *store.Connection, when func(time.Time) string) []string {
	var out []string
	for _, sec := range spec.Secrets {
		if c != nil && c.SealedSecret != nil {
			if set, ok := c.SecretsSet[sec.Key]; ok {
				out = append(out, fmt.Sprintf("%s: Saved by %s, %s.", sec.Label, cmpBy(set.By), when(set.At)))
				continue
			}
		}
		out = append(out, sec.Label+": not saved.")
	}
	return out
}

func cmpBy(by string) string {
	if by == "" {
		return "someone"
	}
	return by
}

// RepoChoice is one repository in "Which repositories may use it".
type RepoChoice struct {
	Name string
	// Ticked: it may use the connection now (saved).
	Ticked bool
	// Locked: it can't be ticked (public, or not known to be private);
	// Line says why.
	Locked bool
	Line   string
}

// MaxRepoChoices is the most repositories the list shows.
const MaxRepoChoices = store.MaxMayServe

// RepoChoices are the repositories offered for a connection: names (the
// workspace's account's repositories the person sees), each ticked when
// saved holds it. A repository private doesn't vouch for is locked with
// PublicLine; a saved one is always listed, ticked and never locked (it
// was checked when it was added, and the server checks it again at each
// read). Sorted by name, at most MaxRepoChoices.
func RepoChoices(names, saved []string, private func(repo string) bool) []RepoChoice {
	seen := map[string]bool{}
	var out []RepoChoice
	add := func(name string, ticked bool) {
		k := strings.ToLower(strings.TrimSpace(name))
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		c := RepoChoice{Name: strings.TrimSpace(name), Ticked: ticked}
		if !ticked && (private == nil || !private(c.Name)) {
			c.Locked, c.Line = true, PublicLine
		}
		out = append(out, c)
	}
	for _, s := range saved {
		add(s, true)
	}
	for _, n := range names {
		add(n, false)
	}
	slices.SortFunc(out, func(a, b RepoChoice) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	if len(out) > MaxRepoChoices {
		out = out[:MaxRepoChoices]
	}
	return out
}

// Picked is what the form chose: every choice that isn't locked when all
// ("Select all") is ticked, otherwise the ticked names that are offered
// and not locked. A name the list didn't offer is dropped, so a post can't
// add a repository the page never showed as one to pick; the integrations
// API checks the rest again (each one private, of the workspace).
func Picked(ticked []string, all bool, choices []RepoChoice) []string {
	want := map[string]bool{}
	for _, t := range ticked {
		want[strings.ToLower(strings.TrimSpace(t))] = true
	}
	out := []string{}
	for _, c := range choices {
		if !c.Locked && (all || want[strings.ToLower(c.Name)]) {
			out = append(out, c.Name)
		}
	}
	return out
}

// ReadThrough counts the documents listed on Rules that read from integ:
// those Disconnect stops reading. Each list is one level's saved
// references (the workspace's, and each repository's it serves).
func ReadThrough(integ string, lists ...[]store.StoredReference) int {
	n := 0
	for _, l := range lists {
		for _, r := range l {
			if r.Source == integ {
				n++
			}
		}
	}
	return n
}

// NotConnected is a Rules line for a source that reads through a
// connection and has none here: "Confluence isn't connected for this
// repository.", and either Href, the workspace's Settings › Documents, for
// someone who may connect it, or Ask.
type NotConnected struct {
	Text, Href, Ask string
	// Source is the source's name.
	Source string
}

// NotConnectedLines are the NotConnected lines for a Rules page at place
// ("repository" or "workspace"): one for each source in all that reads
// through a connection, isn't offered there (no connection covers it) and
// has a document listed there that the viewer sees (listed: each one's
// source name). href is the workspace's Settings ›
// Documents for someone who may connect it, "" for anyone else.
func NotConnectedLines(all []sources.DocSource, offered func(sources.DocSource) bool, place string, listed []string, href string) []NotConnected {
	var out []NotConnected
	for _, src := range all {
		if _, through := sources.ThroughOf(src); !through || (offered != nil && offered(src)) {
			continue
		}
		if !slices.Contains(listed, src.Name()) {
			continue
		}
		l := NotConnected{Text: fmt.Sprintf("%s isn't connected for this %s.", src.Spec().Title, place), Href: href, Source: src.Name()}
		if href == "" {
			l.Ask = AskAdmin
		}
		out = append(out, l)
	}
	return out
}

// FormValues are a form's values for opts, each field named prefix:key
// (the shared fields part's names): trimmed, one entry per line for a
// list, and left out when empty. get reads one field.
func FormValues(get func(field string) string, prefix string, opts []integration.Option) map[string]string {
	out := map[string]string{}
	for _, o := range opts {
		v := strings.TrimSpace(strings.ReplaceAll(get(prefix+":"+o.Key), "\r\n", "\n"))
		if v != "" {
			out[o.Key] = v
		}
	}
	return out
}

// AccountOffer is one "Use the same account as …" choice on a source's
// Connect form: a saved connection of another source whose sign-in the new
// one can take over (integration.Account). Name is that source's
// registered name, Title what the page shows. Nothing of the account (its
// site, email or token) is in it: the server takes them over.
type AccountOffer struct {
	Name, Title string
}

// AccountOffers are the choices for a new connection of spec in one
// workspace: each source in specs connected there (saved, by name) with a
// token saved and not revoked, on a site spec shares (integration.SameAccount),
// whose options spec takes all of from it and accepts (so the form has
// nothing of the account left to type). In specs' order; none when spec
// shares no account.
func AccountOffers(spec integration.Spec, specs []integration.Spec, saved map[string]*store.Connection) []AccountOffer {
	var out []AccountOffer
	for _, from := range specs {
		c := saved[from.Name]
		if c == nil || c.SealedSecret == nil || c.RevokedAt != nil {
			continue
		}
		options, secrets, ok := integration.SameAccount(from, c.Options, spec)
		if !ok || !takesAll(spec, options, secrets) {
			continue
		}
		if slices.ContainsFunc(secrets, func(k string) bool { _, set := c.SecretsSet[k]; return !set }) {
			continue
		}
		if _, err := spec.CheckOptions(options); err != nil {
			continue
		}
		out = append(out, AccountOffer{Name: from.Name, Title: from.Title})
	}
	return out
}

// takesAll is whether options and secrets cover every option of spec and
// every secret a person gives it.
func takesAll(spec integration.Spec, options map[string]string, secrets []string) bool {
	for _, o := range spec.Options {
		if _, ok := options[o.Key]; !ok {
			return false
		}
	}
	for _, sec := range spec.Secrets {
		if !sec.Made && !slices.Contains(secrets, sec.Key) {
			return false
		}
	}
	return true
}
