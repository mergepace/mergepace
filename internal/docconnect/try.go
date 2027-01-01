package docconnect

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// Trying a connection before it is saved: with the key a person pasted,
// what it can see (to pick from), and whether what was picked can be read.
// Nothing here saves anything.

// Form is what a source's Connect form holds.
type Form struct {
	Options map[string]string `json:"options"`
	Scope   map[string]string `json:"scope"`
	// Secrets are the ones typed; one left empty stands for the saved one.
	Secrets map[string]string `json:"secrets"`
	// Look asks what the key can see and takes a form that isn't filled in
	// yet; without it the form is tried as it would be saved.
	Look bool `json:"look"`
}

// Tried is what trying a form came to.
type Tried struct {
	OK bool `json:"ok"`
	// Message says what was read, or what to change.
	Message string `json:"message"`
	// Places can be picked, when Look asked and the source can list them.
	Places []sources.PlaceSeen `json:"seen,omitempty"`
}

// Try tries form with c, a source. The caller's ctx bounds the calls, and g
// checks and logs them: only what the form picks is read, and the list of
// what the key can see only when Look asks.
func Try(ctx context.Context, c integration.Connectable, g integration.Guard, form Form, was integration.Kept) Tried {
	spec := c.Spec()
	keys, problem := spec.SecretsFor(form.Options, form.Secrets, was)
	if form.Look {
		if problem != "" && len(form.Secrets) == 0 {
			return Tried{} // no key to look with yet
		}
		return look(ctx, c, g, form, keys, problem)
	}
	if problem != "" {
		return Tried{Message: problem}
	}
	options, err := spec.CheckOptions(form.Options)
	if err != nil {
		return Tried{Message: err.Error()}
	}
	scope, err := spec.CheckScope(form.Scope)
	if err != nil {
		return Tried{Message: err.Error()}
	}
	g.Spec, g.Scope, g.Test = spec, scope, true
	msg, err := c.Test(integration.WithGuard(ctx, &g), integration.Connection{Options: options, Scope: scope, Secrets: keys})
	if err != nil {
		return Tried{Message: err.Error()}
	}
	return Tried{OK: true, Message: msg}
}

func look(ctx context.Context, c integration.Connectable, g integration.Guard, form Form, keys map[string]string, problem string) Tried {
	p, ok := c.(sources.Placer)
	if !ok {
		return Tried{}
	}
	if problem != "" {
		return Tried{Message: problem}
	}
	spec := c.Spec()
	options, err := spec.CheckOptions(form.Options)
	if err != nil {
		return Tried{Message: err.Error()}
	}
	g.Spec, g.Scope, g.Test = spec, nil, true
	g.Spec.Reaches = func(r integration.Request) (integration.Reach, bool) { return integration.Reach{}, p.Listing(r) }
	places, err := sources.PlacesOf(integration.WithGuard(ctx, &g), p, integration.Connection{Options: options, Secrets: keys})
	if err != nil {
		return Tried{Message: err.Error()}
	}
	what := "anything"
	if len(spec.Scope) > 0 {
		what = "any " + strings.ToLower(spec.Scope[0].Label)
	}
	if len(places) == 0 {
		return Tried{Message: "This key can't see " + what + " yet. In " + spec.Title + ", give it access to what agents should read, then press Look again."}
	}
	return Tried{OK: true, Places: places}
}

// SameReach is whether form reads nothing the saved connection c doesn't:
// the same options, no new key and no new entry. Saving it needs no try, so
// an app that is down never keeps a person from taking access away.
func SameReach(c store.Connection, form Form) bool {
	if c.SealedSecret == nil || len(form.Secrets) > 0 {
		return false
	}
	trimmed := func(m map[string]string) map[string]string {
		out := maps.Clone(m)
		maps.DeleteFunc(out, func(_, v string) bool { return strings.TrimSpace(v) == "" })
		return out
	}
	if !maps.Equal(trimmed(c.Options), trimmed(form.Options)) {
		return false
	}
	for k, v := range form.Scope {
		had := sources.EntryLines(c.Scope[k])
		for _, e := range sources.EntryLines(v) {
			if !slices.ContainsFunc(had, func(h string) bool { return strings.EqualFold(h, e) }) {
				return false
			}
		}
	}
	return true
}

// Tick is one entry to pick in a source's form.
type Tick struct {
	Entry, Title string
	On           bool
}

// Ticks are the entries to pick from: those the key sees, with now (the
// entries of the form, one per line) ticked, and after them the ones in now
// that the key can't see. nil when the key sees more than one list shows.
func Ticks(places []sources.PlaceSeen, now string) []Tick {
	if len(places) == 0 || len(places) >= sources.MaxPlaces {
		return nil
	}
	left := sources.EntryLines(now)
	var out []Tick
	for _, p := range places {
		t := Tick{Entry: p.Entry, Title: p.Title}
		left = slices.DeleteFunc(left, func(e string) bool {
			same := strings.EqualFold(e, p.Entry)
			t.On = t.On || same
			return same
		})
		out = append(out, t)
	}
	for _, e := range left {
		out = append(out, Tick{Entry: e, Title: e + " (this key can't see it)", On: true})
	}
	return out
}

// TickOnly ticks the one repository that can be picked, when there is just
// one: a new connection is for it.
func TickOnly(repos []RepoChoice) {
	only := -1
	for i, r := range repos {
		if !r.Locked {
			if only >= 0 {
				return
			}
			only = i
		}
	}
	if only >= 0 {
		repos[only].Ticked = true
	}
}
