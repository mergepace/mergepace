// Package agent holds the agent adapters: one for each coding agent that
// `mergepace work` can run by name. An adapter says how to run one start
// headless, its headless defaults, its tier presets, how to check, install
// and sign in to the agent, and how to read the agent's usage from its
// output; nothing outside an adapter names an agent or a model. Adding one is a file here, its test
// (agenttest.Run) and a docs page. Design: docs/design/launch, "Agent
// adapters with presets".
package agent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Adapter is one coding agent.
type Adapter interface {
	// Name is the name `--agent` takes, e.g. "claude".
	Name() string
	// Spec describes the adapter on the integrations base (Area agent).
	Spec() integration.Spec
	// Command is the command for one run: the agent's headless command,
	// then extra (the person's own arguments, passed on as they are), then
	// "--" and task as the last argument, so an option that takes a list
	// can't swallow the task (an agent that takes the task as an option's
	// value has that option there instead: TaskOptioner). It never changes
	// extra.
	Command(extra []string, task string) []string
	// Defaults are the headless defaults that come first in extra: the
	// narrowest tool and sandbox options the agent offers that still let it
	// edit files in its folder, run commands, push and call Mergepace. Never
	// an option that skips every permission. The person may replace them
	// (mergepace work --agent-args). They can't limit the network: that is
	// the container's job. Every call returns a new slice.
	Defaults() []string
	// SetByDefaults returns the arguments in args that set something
	// Defaults also sets (a tool list, a permission mode, a sandbox), as
	// they appear in args; nil when there are none. mergepace work refuses
	// such arguments next to the defaults, because some agents add repeated
	// lists up, which would make saved arguments looser.
	SetByDefaults(args []string) []string
	// SetByTier returns the arguments in args that set something the tier
	// presets set (the model, or how hard it reasons), as they appear in
	// args; nil when there are none. When the person's own arguments for
	// every run (mergepace work --args) set it, the worker leaves the
	// presets out, so a model chosen before the presets existed still runs.
	SetByTier(args []string) []string
	// Tier is the adapter's preset for tier ("light", "standard" or
	// "strong"): the arguments that pick its model or setting, using the
	// vendor's stable aliases. nil for a tier it has no preset for, or a
	// name it doesn't know. Every call returns a new slice.
	Tier(tier string) []string
	// Looser returns, in plain words, what args allow that Defaults don't:
	// one line for each option that widens them (a broader permission
	// mode, more tools, folders outside the agent's own, no sandbox) or
	// that the adapter can't compare with them (an option it doesn't
	// know, a settings file or profile it can't read), which counts as
	// looser, and one for each control the defaults set that args leave
	// out (the agent's own settings then decide, which Mergepace can't
	// read, so that counts as looser too). args are every argument a run gets before the task (the
	// defaults or the person's --agent-args, then --args and the tier's).
	// nil when nothing is looser. mergepace work and mergepace setup list
	// these under "Looser:" before the worker starts.
	Looser(args []string) []string
	// Setup is how a person checks, installs and signs in to the agent.
	Setup() Setup
	// Collector reads one run's output into a usage report. Every call
	// returns a new collector.
	Collector() usage.Collector
}

// Enver is an adapter whose headless runs need environment variables of
// their own, set by mergepace work for every run (after the computer's, so
// they win): for example, to keep the agent from loading tools it would
// otherwise bring from the person's own account.
type Enver interface {
	// Env is the variables every run gets. Every call returns a new map.
	Env() map[string]string
}

// TaskOptioner is an adapter whose agent takes the task as the value of an
// option rather than after "--".
type TaskOptioner interface {
	// TaskOption is that option, e.g. "-p": Command's last argument but one.
	TaskOption() string
}

// RunEnv is a's Env when it is an Enver; nil when it isn't, or a is nil.
func RunEnv(a Adapter) map[string]string {
	if e, ok := a.(Enver); ok {
		return e.Env()
	}
	return nil
}

// Resumer is an adapter whose agent can go on with an earlier session of its
// own, with everything that session knew (docs/design/resume/README.md,
// section 4). mergepace work uses it for a run that was interrupted, in that
// run's own folder. An adapter that isn't one starts such a task in a fresh
// folder, from the resume note.
type Resumer interface {
	// Resume is argv (one of Command's) made to go on with the newest
	// session of the folder it runs in, with argv's task as its next
	// message. It fails, without doing anything, when that folder has no
	// session. It never changes argv.
	Resume(argv []string) []string
}

// Setup is how a person gets an agent ready on a machine (used by
// mergepace work, and by mergepace setup).
type Setup struct {
	// Check is a command that succeeds when the agent is installed, e.g.
	// its --version; it never asks anything and never changes anything.
	Check []string
	// Install is the one command a person runs to install the agent, from
	// the vendor's official source.
	Install string
	// SignIn is the one command a person runs to sign in to the agent.
	SignIn string
	// SignedIn is a command that succeeds only when the agent is signed
	// in on this machine; like Check, it never asks or changes anything.
	// Its output is never shown or sent anywhere: Mergepace never sees the
	// agent's own sign-in.
	SignedIn []string
	// SignedInSays, when set, reads the output of SignedIn when it
	// succeeded and reports whether it says the agent is signed in, for an
	// agent whose check doesn't fail when signed out. nil: succeeding is
	// enough.
	SignedInSays func(out string) bool
	// CurrentSays, when set, reads the output of Check and reports whether
	// the installed version is new enough. Output it can't read counts as
	// current: only a version it recognises as too old is reported.
	CurrentSays func(out string) bool
	// Legacy is a command that succeeds when the agent's older, renamed
	// command is installed instead (Check then fails).
	Legacy []string
	// Update is the one command a person runs to move an old install to
	// the current version. Used with CurrentSays and Legacy.
	Update string
	// KeyEnv is the name of the environment variable that holds the
	// agent's API key when it runs without a person signed in (in CI),
	// e.g. ANTHROPIC_API_KEY. "" when the adapter doesn't say: then a
	// person names it. Only the name, never a value.
	KeyEnv string
}

// AnyModel is an adapter whose agent runs any provider's models and has no
// model of its own to fall back on where nobody signed in (in CI): there
// the person names the model, and the variable that holds the key follows
// from the model's provider (the CI launcher docs).
type AnyModel interface {
	// ModelOption is the option that picks the model, e.g. "--model". It
	// takes the model as its value, written option=model.
	ModelOption() string
	// ModelKeyEnv is the variable that holds the API key of model's
	// provider, e.g. for "acme/big" ACME_API_KEY. "" when model names no
	// provider, or one whose sign-in isn't one key: then a person names it.
	ModelKeyEnv(model string) string
	// ModelExample is a model as the agent names them, shown as an
	// example of what to type.
	ModelExample() string
}

// AnyModelOf is a as an AnyModel; false when it isn't one, or a is nil.
func AnyModelOf(a Adapter) (AnyModel, bool) {
	m, ok := a.(AnyModel)
	return m, ok
}

// providerKeyEnv is the usual name of a provider's key variable: the
// provider's name in capitals, anything but letters and digits as _, then
// _API_KEY ("open-router" is OPEN_ROUTER_API_KEY). "" for a name that
// isn't letters, digits, -, _ and . starting with a letter or digit.
func providerKeyEnv(provider string) string {
	if provider == "" || len(provider) > 60 {
		return ""
	}
	var b strings.Builder
	for i, r := range strings.ToLower(provider) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case i > 0 && (r == '-' || r == '_' || r == '.'):
			b.WriteByte('_')
		default:
			return ""
		}
	}
	return b.String() + "_API_KEY"
}

// ModelTierer is an adapter that can tell a tier from the name of the
// model a run used (a usage report's model, usage design): the same
// mapping its tier presets use, read the other way. Mergepace reads a
// connection's size from it when nobody picked one (docs/design/simple,
// "Agents and tokens"). An adapter whose presets don't name models has
// nothing to read and doesn't implement it.
type ModelTierer interface {
	// ModelTier is model's tier ("light", "standard" or "strong"), or ""
	// for a model the adapter doesn't know.
	ModelTier(model string) string
}

// TierOfModel is model's tier as the registered adapters read it: the one
// tier every adapter that knows the model agrees on. "" when none knows it
// or two disagree: the caller counts that as standard, never as stronger.
func TierOfModel(model string) string {
	return tierOfModel(model, All())
}

// tierOfModel is TierOfModel over adapters.
func tierOfModel(model string, adapters []Adapter) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}
	found := ""
	for _, a := range adapters {
		mt, ok := a.(ModelTierer)
		if !ok {
			continue
		}
		t := mt.ModelTier(model)
		if !slices.Contains(Tiers, t) {
			continue
		}
		if found != "" && found != t {
			return ""
		}
		found = t
	}
	return found
}

// aliasTier is the tier whose alias is a part of model's name, between
// separators ("claude-3-5-haiku-latest" has "haiku"), compared without
// case; "" when no alias, or more than one tier's, is in it.
func aliasTier(model string, aliases map[string]string) string {
	parts := strings.FieldsFunc(strings.ToLower(model), func(r rune) bool {
		return !(r >= 'a' && r <= 'z')
	})
	found := ""
	for tier, alias := range aliases {
		if !slices.Contains(parts, alias) {
			continue
		}
		if found != "" {
			return ""
		}
		found = tier
	}
	return found
}

// Tiers are the tier names, weakest first.
var Tiers = []string{"light", "standard", "strong"}

// registry holds the adapters by name.
var registry = new(integration.Registry[Adapter])

// Register adds a to the registry. It panics on a nil adapter or a name
// that is empty, badly formed or already taken (see integration.Registry).
// Adapters call it from an init function.
func Register(a Adapter) { registry.Register(a) }

// For returns the adapter registered under name.
func For(name string) (Adapter, bool) { return registry.Lookup(name) }

// Names returns the registered names, sorted.
func Names() []string { return registry.Names() }

// first are the adapters All starts with. A worker nobody told which agent to
// run takes the first one it finds, so a machine keeps the agent it ran when
// another adapter is added: a new one goes after these, whatever its name.
var first = []string{"claude", "codex", "opencode"}

// All returns the registered adapters: those of first, then the others in
// name order.
func All() []Adapter {
	all := registry.All()
	rank := func(a Adapter) int {
		if i := slices.Index(first, a.Name()); i >= 0 {
			return i
		}
		return len(first)
	}
	slices.SortStableFunc(all, func(a, b Adapter) int { return rank(a) - rank(b) })
	return all
}

// withTask is argv, extra, "--", task: the shape every adapter's headless
// command has.
func withTask(argv []string, extra []string, task string) []string {
	out := make([]string, 0, len(argv)+len(extra)+2)
	out = append(out, argv...)
	out = append(out, extra...)
	return append(out, "--", task)
}

// looserArgs walks args for Looser: each option is looked up in known
// (option name → how many values follow it, and what it allows beyond
// the defaults: "" when nothing). An option given as "name=value" carries
// its value. An option not in known, and a bare argument no option took,
// can't be compared, so it counts as looser.
func looserArgs(args []string, known map[string]looserOpt) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, hasValue := strings.Cut(a, "=")
		o, ok := known[name]
		if !ok || !strings.HasPrefix(name, "-") {
			out = append(out, fmt.Sprintf("%s: an option Mergepace can't compare with the headless defaults", a))
			continue
		}
		var values []string
		switch {
		case hasValue:
			values = []string{value}
		case o.values < 0: // a list: every argument up to the next option
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				values = append(values, args[i])
			}
		default:
			for n := 0; n < o.values && i+1 < len(args); n++ {
				i++
				values = append(values, args[i])
			}
		}
		if o.looser != nil {
			if l := o.looser(values); l != "" {
				out = append(out, l)
			}
		}
	}
	return out
}

// looserOpt is one option Looser knows: how many values follow it (-1: a
// list) and what it allows beyond the defaults (nil or "": nothing).
type looserOpt struct {
	values int
	looser func(values []string) string
}

// always is a looserOpt.looser that always says line.
func always(line string) func([]string) string {
	return func([]string) string { return line }
}

// looserWithout is looserArgs, and a line for each option in needed (its name,
// then the line) that args leave out.
func looserWithout(args []string, known map[string]looserOpt, needed ...[2]string) []string {
	out := looserArgs(args, known)
	for _, n := range needed {
		if len(optionsNamed(args, n[0])) == 0 {
			out = append(out, n[1])
		}
	}
	return out
}

// optionsNamed returns the arguments in args that are one of names, given
// as "name" or "name=value".
func optionsNamed(args []string, names ...string) []string {
	var out []string
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains(names, name) {
			out = append(out, a)
		}
	}
	return out
}

// SharedSkillsFolder is where skills go for an agent whose Spec names no
// folder of its own: the shared Agent Skills folder.
const SharedSkillsFolder = ".agents/skills"

// SkillsFolder is the folder, from the repository root, where a's run
// looks for skills: its Spec's SkillsFolder, else SharedSkillsFolder (also
// for a nil a).
func SkillsFolder(a Adapter) string {
	if a != nil {
		if f := strings.Trim(a.Spec().SkillsFolder, "/"); f != "" {
			return f
		}
	}
	return SharedSkillsFolder
}

// SkillsLimiter is an adapter that can start its agent with only the
// skills in the checkout (Spec.CanLimitSkills is then true).
type SkillsLimiter interface {
	// SkillsOnlyArgs are the arguments that limit the run to the skills
	// in the checkout. Every call returns a new slice.
	SkillsOnlyArgs() []string
}

// SkillsOnlyArgs are the arguments that limit a's run to the checkout's
// skills, and whether a can: false for a nil adapter, one that doesn't say
// so in its Spec, or one without the arguments.
func SkillsOnlyArgs(a Adapter) ([]string, bool) {
	if a == nil || !a.Spec().CanLimitSkills {
		return nil, false
	}
	l, ok := a.(SkillsLimiter)
	if !ok {
		return nil, false
	}
	args := l.SkillsOnlyArgs()
	return args, len(args) > 0
}
