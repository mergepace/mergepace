package trackers

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Typed is what a tracker's form holds.
type Typed struct {
	Options map[string]string `json:"options"`
	// Secrets are the ones typed; one left empty stands for the saved one.
	Secrets map[string]string `json:"secrets"`
	// Look asks what could be picked too, and takes a form that isn't
	// filled in yet; without it the form is tried as it would be saved.
	Look bool `json:"look"`
}

// Saved is what is saved of the same connection: nothing for a new one.
type Saved struct{ Options, Secrets map[string]string }

// Tried is what trying a form came to.
type Tried struct {
	OK bool `json:"ok"`
	// Message says what was found, or what to change.
	Message string `json:"message"`
	Tasks   int    `json:"tasks"`
	// Places can be picked, when Look asked and the key can list them.
	Places []taskhelp.Place `json:"places,omitempty"`
}

// Try tries the form without saving anything.
func Try(ctx context.Context, t connected.Tracker, form Typed, was Saved) Tried {
	spec := t.Spec()
	if form.Look && !hasKeys(spec, form, was) {
		return Tried{} // nothing to look with yet
	}
	keys, problem := secretsFor(spec, form, was)
	if problem != "" {
		return Tried{Message: problem}
	}
	conn, out := integration.Connection{Options: form.Options, Secrets: keys}, Tried{}
	if f := t.Form(); form.Look && f.Lists {
		places, err := t.Places(ctx, conn)
		if err != nil {
			return Tried{Message: sentence(err.Error())}
		}
		out.Places = places
		if strings.TrimSpace(form.Options[f.Place]) == "" {
			out.OK, out.Message = true, "Pick the "+strings.ToLower(optionLabel(spec, f.Place))+"."
			if len(places) == 0 {
				out.OK, out.Message = false, taskhelp.CanSee(strings.ToLower(optionLabel(spec, f.Place)), nil)+" Give it access in "+spec.Title+", or paste another one."
			}
			return out
		}
	}
	options, err := spec.CheckOptions(form.Options)
	if err != nil {
		out.Message = sentence(err.Error())
		return out
	}
	conn.Options = options
	found, err := t.Try(ctx, conn)
	if err != nil {
		out.Message = sentence(err.Error())
		return out
	}
	out.OK, out.Message, out.Tasks = true, found.String(), found.Tasks
	return out
}

// hasKeys says whether every secret is typed or saved.
func hasKeys(spec integration.Spec, form Typed, was Saved) bool {
	for _, s := range spec.Secrets {
		if cmp.Or(form.Secrets[s.Key], was.Secrets[s.Key]) == "" {
			return false
		}
	}
	return true
}

// secretsFor are the secrets to try form with, or what to paste: a saved
// secret is never sent to another address than the one it was given for.
func secretsFor(spec integration.Spec, form Typed, was Saved) (map[string]string, string) {
	moved := ""
	for _, o := range spec.Options {
		now := cmp.Or(strings.TrimSpace(form.Options[o.Key]), o.Default)
		if o.Kind == integration.OptionURL && !strings.EqualFold(strings.TrimRight(now, "/"), strings.TrimRight(was.Options[o.Key], "/")) {
			moved = o.Label
		}
	}
	out := map[string]string{}
	for _, s := range spec.Secrets {
		switch typed, saved := form.Secrets[s.Key], was.Secrets[s.Key]; {
		case typed != "":
			out[s.Key] = typed
		case saved == "":
			return nil, "Paste the " + lowerFirst(s.Label) + "."
		case moved != "":
			return nil, fmt.Sprintf("The %s changed, so paste the %s too: a saved one is never sent to a new address.", lowerFirst(moved), lowerFirst(s.Label))
		default:
			out[s.Key] = saved
		}
	}
	return out, ""
}

func optionLabel(spec integration.Spec, key string) string {
	for _, o := range spec.Options {
		if o.Key == key {
			return o.Label
		}
	}
	return key
}

// Choice is one place in the form's list.
type Choice struct {
	Value, Text string
	Picked      bool
}

// Choices are the places to pick from, with now picked: nil when there are
// none, or too many to list, and the place is typed.
func Choices(places []taskhelp.Place, now string) []Choice {
	if len(places) == 0 || len(places) >= sources.MaxPlaces {
		return nil
	}
	now = strings.TrimSpace(now)
	var out []Choice
	picked := false
	for _, p := range places {
		c := Choice{Value: p.Key, Text: p.String(), Picked: now != "" && strings.EqualFold(p.Key, now)}
		picked = picked || c.Picked
		out = append(out, c)
	}
	switch {
	case picked:
		return out
	case now == "":
		return append([]Choice{{Text: "Pick one", Picked: true}}, out...)
	}
	return append([]Choice{{Value: now, Text: now + " (this key can't see it)", Picked: true}}, out...)
}
