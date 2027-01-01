package docconnect

import (
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// Connecting an app from one document's address: the site and what the
// connection may read come from the address, so a person gives only the key.

// Opening is the connection the document at one address needs.
type Opening struct {
	Spec integration.Spec
	// Options and Scope are what the address says; Ask are the options a
	// person still types (an account's email).
	Options, Scope map[string]string
	Ask            []integration.Option
	// Conn is the workspace's connection when it has one that doesn't serve
	// the repository: it only has to be let.
	Conn *store.Connection
	// Same is the connection whose account this one can use: nothing is
	// typed.
	Same *AccountOffer
}

// maxOpeningAsks is the most options typed beside the key: with more, the
// workspace's own form is the place.
const maxOpeningAsks = 1

// OpeningFor is the connection the document at address of src needs, in a
// workspace with the connections saved (by name). ok is false when the
// address doesn't say enough, or src connects another way (a sign-in of its
// own, several keys).
func OpeningFor(src sources.Through, address string, specs []integration.Spec, saved map[string]*store.Connection) (o Opening, ok bool) {
	spec := src.Spec()
	if src.Check(address) != nil {
		return Opening{}, false
	}
	if c := saved[spec.Name]; c != nil {
		if c.SealedSecret == nil || c.RevokedAt != nil || c.Left() {
			return Opening{}, false
		}
		key, entry, err := src.Entry(integration.Connection{Options: c.Options, Scope: c.Scope}, address)
		if err != nil {
			return Opening{}, false
		}
		return Opening{Spec: spec, Options: c.Options, Scope: sources.AddEntry(c.Scope, key, entry), Conn: c}, true
	}
	if spec.SignIn != nil || len(spec.Secrets) != 1 || spec.Secrets[0].Made {
		return Opening{}, false
	}
	o = Opening{Spec: spec, Options: optionsAt(src, address)}
	for _, opt := range spec.Options {
		if o.Options[opt.Key] == "" && opt.Default == "" {
			o.Ask = append(o.Ask, opt)
		}
	}
	if len(o.Ask) > maxOpeningAsks {
		return Opening{}, false
	}
	// An address read needs every option: one a person types stands in.
	placed := map[string]string{}
	for _, opt := range spec.Options {
		placed[opt.Key] = o.Options[opt.Key]
	}
	for _, opt := range o.Ask {
		placed[opt.Key] = "someone@example.com"
	}
	key, entry, err := src.Entry(integration.Connection{Options: placed}, address)
	if err != nil {
		return Opening{}, false
	}
	o.Scope = map[string]string{key: entry}
	for _, offer := range AccountOffers(spec, specs, saved) {
		if same, _, shares := integration.SameAccount(specOf(specs, offer.Name), saved[offer.Name].Options, spec); shares && sameSite(spec, same, o.Options) {
			o.Same, o.Ask = &offer, nil
			break
		}
	}
	return o, true
}

// optionsAt are the options the address of one of src's documents says: its
// site, for a source that knows its own addresses (sources.Hosted).
func optionsAt(src sources.Through, address string) map[string]string {
	a := src.Spec().Account
	h, hosted := src.(sources.Hosted)
	u, err := url.Parse(strings.TrimSpace(address))
	if a == nil || a.SiteOptions == nil || !hosted || err != nil || u.Scheme != "https" || u.Port() != "" || !h.Hosts(u) {
		return map[string]string{}
	}
	return a.SiteOptions("https://" + strings.ToLower(u.Hostname()))
}

// sameSite is whether two connections of spec are on one site.
func sameSite(spec integration.Spec, a, b map[string]string) bool {
	return spec.Account != nil && spec.Account.Site != nil && spec.Account.Site(a) != "" && spec.Account.Site(a) == spec.Account.Site(b)
}

func specOf(specs []integration.Spec, name string) integration.Spec {
	for _, s := range specs {
		if s.Name == name {
			return s
		}
	}
	return integration.Spec{}
}

// Says is the line over what is asked, for the repository repo.
func (o Opening) Says(repo string) string {
	switch {
	case o.Conn != nil:
		return "This page is in " + o.Spec.Title + ", which your workspace connected, but not for " + repo + " yet. This lets " + repo + " use it."
	case o.Same != nil:
		return "This page is in " + o.Spec.Title + ". Mergepace can read it with the account you connected for " + o.Same.Title + ", so there is nothing to type."
	}
	return "This page is in " + o.Spec.Title + ". Connect " + o.Spec.Title + " to read it: Mergepace then reads only " + o.reads() + ", for " + repo + "."
}

// reads is what the connection may read, in words.
func (o Opening) reads() string {
	for _, s := range o.Spec.Scope {
		if e := o.Scope[s.Key]; e != "" {
			return Widening{Label: s.Label, Entry: e}.what()
		}
	}
	return "this page"
}
