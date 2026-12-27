package panels

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// unasked are the parts of a setting no panel asks about, by their names.
var unasked = map[string]string{"plan_limit.holds_all": "All work waits at the plan limit"}

// AlsoGoes are the lines about the parts of set that feature f's panel doesn't
// show and that change when own, the value set here, is given up for next, the
// one above it (above names it). A level holds a setting whole, so giving it up
// takes them too: whoever saves it asks about them first.
func AlsoGoes(f featurelist.Feature, v Values, set levels.Setting, own, next any, above string) (lines []string) {
	names, codec := v.Names(), v.Codec()
	f = f.For(names)
	say := func(name string, a featurelist.Ask) {
		from, to := codec.Text(a.Key, own), codec.Text(a.Key, next)
		if from == to || from == Own { // Own: rules of their own, which are listed one by one
			return
		}
		in := func(text string) string {
			if a.Field != nil && a.Field.Kind == featurelist.List && text != "" {
				return strings.Join(Entries(text), ", ")
			}
			return Say(a, text)
		}
		then := above
		if to != Own {
			then = in(to)
		}
		lines = append(lines, "Also changes: "+name+", "+in(from)+" → "+then)
	}
	for _, x := range featurelist.All() {
		x = x.For(names)
		for _, a := range x.Asks {
			of, ok := SettingOf(a.Key)
			if !ok || of != set || slices.ContainsFunc(f.Asks, func(mine featurelist.Ask) bool { return mine.Key == a.Key }) {
				continue
			}
			say(x.Name, a)
		}
	}
	for key, name := range unasked {
		if parts[key] == set {
			say(name, featurelist.Ask{Key: key})
		}
	}
	if bs, _ := own.(settings.Budgets); len(bs) > 1 {
		lines = append(lines, "Also goes: every other budget set here")
	}
	return lines
}
