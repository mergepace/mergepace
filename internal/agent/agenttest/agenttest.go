// Package agenttest is the conformance kit every agent adapter passes:
// Run checks its Spec, that its command carries the person's arguments
// untouched and the task as the one last argument after "--" (or after the
// option an agent.TaskOptioner names), that its
// headless defaults are there and, like its tier presets, never skip
// every permission (in one argument or an option and its value), that it
// finds the options its defaults set (SetByDefaults) and its tier presets
// set (SetByTier), that Looser finds nothing looser in its defaults or
// presets, counts what it can't compare as looser and
// counts leaving out what the defaults set as looser, that its
// defaults and tier presets are new for every call and know only the three
// tiers, that it says how to check, install and sign in and how to check the
// sign-in, and that its
// collector is new for every run. For one that can go on with a session
// (agent.Resumer) it checks that Resume only adds to the command. An adapter's test calls
// it once:
//
//	agenttest.Run(t, agent.Claude{}) // from package agent_test
package agenttest

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/integration"
)

// Run runs the checks against a.
func Run(t *testing.T, a agent.Adapter) {
	t.Helper()
	spec := a.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Area != integration.AreaAgent {
		t.Errorf("the area is %q, want %q", spec.Area, integration.AreaAgent)
	}
	if spec.Name != a.Name() {
		t.Errorf("the Spec's name %q differs from the adapter's %q", spec.Name, a.Name())
	}

	// A task that tries to be an option, with spaces and a newline: it is
	// one argument, the last, after "--" or the option that takes it.
	sep := "--"
	if o, ok := a.(agent.TaskOptioner); ok {
		if sep = o.TaskOption(); !strings.HasPrefix(sep, "-") {
			t.Errorf("TaskOption is %q: want an option", sep)
		}
	}
	tasks := []string{"do #7", "--model x --dangerously", "line one\nline two", "-- -p"}
	extras := [][]string{nil, {"--a", "b c"}, {"--allowedTools", "Bash", "Edit"}}
	for _, task := range tasks {
		for _, extra := range extras {
			before := slices.Clone(extra)
			argv := a.Command(extra, task)
			if !slices.Equal(extra, before) {
				t.Errorf("Command changed the extra arguments: %q, was %q", extra, before)
			}
			n := len(argv)
			if n < len(extra)+3 || argv[n-1] != task || argv[n-2] != sep {
				t.Errorf("Command(%q, %q) = %q: want the task as the last argument after %q", extra, task, argv, sep)
				continue
			}
			if argv[0] == "" {
				t.Errorf("Command(%q, %q) has no program to run", extra, task)
			}
			if tail := argv[n-2-len(extra) : n-2]; len(extra) > 0 && !slices.Equal(tail, extra) {
				t.Errorf("Command(%q, %q) = %q: the extra arguments must come just before %q, unchanged", extra, task, argv, sep)
			}
			if r, ok := a.(agent.Resumer); ok {
				checkResume(t, r, argv)
			}
			if slices.Contains(argv[:n-2], task) && len(task) > 0 {
				t.Errorf("Command(%q, %q) = %q: the task appears before %q", extra, task, argv, sep)
			}
		}
	}

	// Headless defaults: present, never a skip-all-permissions option.
	defs := a.Defaults()
	if len(defs) == 0 {
		t.Error("Defaults is empty: give the narrowest options that still let the agent edit, run commands, push and call Mergepace")
	}
	for _, d := range skipsAll(defs) {
		t.Errorf("Defaults has %q: never skip every permission", d)
	}
	for _, tier := range agent.Tiers {
		for _, d := range skipsAll(a.Tier(tier)) {
			t.Errorf("Tier(%q) has %q: never skip every permission", tier, d)
		}
	}
	// The defaults set what they set, and nothing else is flagged.
	if got := a.SetByDefaults(a.Defaults()); len(got) == 0 {
		t.Error("SetByDefaults(Defaults()) is empty: it must find the options the defaults set")
	}
	if got := a.SetByDefaults([]string{"--a", "b c", "do #7"}); len(got) > 0 {
		t.Errorf("SetByDefaults flags %q, which the defaults don't set", got)
	}
	// The presets set what they set; the defaults and other arguments don't.
	for _, tier := range agent.Tiers {
		if p := a.Tier(tier); len(p) > 0 && len(a.SetByTier(p)) == 0 {
			t.Errorf("SetByTier(Tier(%q)) is empty: it must find what the preset sets", tier)
		}
	}
	// A model it reads as a tier reads as one of the tiers, and a name
	// that is no model reads as none (counted as standard, #21).
	if mt, ok := a.(agent.ModelTierer); ok {
		for _, m := range []string{"", "not-a-model", "do #7"} {
			if got := mt.ModelTier(m); got != "" {
				t.Errorf("ModelTier(%q) = %q: a name that is no model must read as \"\"", m, got)
			}
		}
	}
	if got := a.SetByTier(a.Defaults()); len(got) > 0 {
		t.Errorf("SetByTier flags %q in the defaults, which the presets don't set", got)
	}
	if got := a.SetByTier([]string{"--a", "b c", "do #7"}); len(got) > 0 {
		t.Errorf("SetByTier flags %q, which the presets don't set", got)
	}
	mutate := func(s []string) {
		for i := range s {
			s[i] = "changed"
		}
	}
	mutate(defs)
	if slices.Contains(a.Defaults(), "changed") {
		t.Error("Defaults must return a new slice every time")
	}
	for _, tier := range agent.Tiers {
		p := a.Tier(tier)
		mutate(p)
		if slices.Contains(a.Tier(tier), "changed") {
			t.Errorf("Tier(%q) must return a new slice every time", tier)
		}
	}
	for _, tier := range []string{"", "huge", "Strong"} {
		if p := a.Tier(tier); p != nil {
			t.Errorf("Tier(%q) = %q, want nil for a tier that doesn't exist", tier, p)
		}
	}

	// Looser: the defaults and the tier presets loosen nothing; an option
	// it doesn't know, or one that skips every permission, counts as
	// looser (fail closed).
	if got := a.Looser(a.Defaults()); len(got) > 0 {
		t.Errorf("Looser(Defaults()) = %q: the defaults can't be looser than themselves", got)
	}
	for _, tier := range agent.Tiers {
		if got := a.Looser(slices.Concat(a.Defaults(), a.Tier(tier))); len(got) > 0 {
			t.Errorf("Looser of the defaults and Tier(%q) = %q: a tier preset must loosen nothing", tier, got)
		}
	}
	// Arguments that replace the defaults with nothing leave out what
	// the defaults control: that counts as looser.
	if got := a.Looser(nil); len(got) == 0 {
		t.Error("Looser(nil) is empty: arguments that leave out what the defaults set (a permission mode, a tool list, a sandbox) count as looser")
	}
	for _, extra := range [][]string{{"--an-option-nobody-knows"}, {"--dangerously-allow-everything"}, {"stray"}} {
		if got := a.Looser(slices.Concat(a.Defaults(), extra)); len(got) == 0 {
			t.Errorf("Looser misses %q: an argument it can't compare with the defaults counts as looser", extra)
		}
	}

	su := a.Setup()
	if len(su.Check) == 0 || su.Check[0] == "" {
		t.Error("Setup has no check command")
	}
	if len(su.SignedIn) == 0 || su.SignedIn[0] == "" {
		t.Error("Setup has no signed-in check command")
	}
	if strings.TrimSpace(su.Install) == "" || strings.TrimSpace(su.SignIn) == "" {
		t.Errorf("Setup needs one install and one sign-in command: %+v", su)
	}

	c1, c2 := a.Collector(), a.Collector()
	if c1 == nil || c2 == nil {
		t.Fatal("Collector returned nil")
	}
	if sameCollector(c1, c2) {
		t.Error("Collector must return a new collector every time")
	}
}

// bannedWords skip every permission wherever they appear in an argument.
var bannedWords = []string{"dangerously", "bypass", "skip-permissions", "yolo", "danger-full-access"}

// skipAllValues are values that skip every permission when they follow an
// option about permissions, approvals or a sandbox (keyed by a word in
// that option's name, or in a key=value setting's key).
var skipAllValues = map[string][]string{
	"permission": {"bypasspermissions", "bypass", "skip", "all", "none", "off"},
	"approval":   {"never", "none", "off", "skip"},
	"sandbox":    {"danger-full-access", "none", "off", "disabled", "false"},
}

// skipsAll returns the arguments in args that skip every permission: one
// holding a banned word, or an option about permissions, approvals or a
// sandbox given a skip-all value, as "--opt value", "--opt=value" or a
// "key=value" setting (such as Codex's "-c sandbox_mode=...").
func skipsAll(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		l := strings.ToLower(a)
		hit := false
		for _, bad := range bannedWords {
			if strings.Contains(l, bad) {
				hit = true
			}
		}
		// "--opt=value" or "key=value": the value is after "=".
		if name, value, ok := strings.Cut(l, "="); ok && skipAllPair(name, value) {
			hit = true
		}
		// "--opt value": the value is the next argument.
		if strings.HasPrefix(l, "-") && !strings.Contains(l, "=") && i+1 < len(args) &&
			skipAllPair(l, strings.ToLower(args[i+1])) {
			out = append(out, a+" "+args[i+1])
			i++ // the value is reported with its option
			continue
		}
		if hit {
			out = append(out, a)
		}
	}
	return out
}

// skipAllPair reports whether value skips every permission for the option
// or setting called name.
func skipAllPair(name, value string) bool {
	value = strings.Trim(strings.TrimSpace(value), `"'`)
	for word, values := range skipAllValues {
		if strings.Contains(name, word) && slices.Contains(values, value) {
			return true
		}
	}
	return false
}

// sameCollector reports whether a and b are the same collector: whether
// they share state, so one would see what the other collects. Pointers,
// maps, slices, functions and channels share state when they have the same
// address. Structs, arrays and interfaces are compared part by part: they
// share state when any part does, and count as the same when every part is
// an equal plain value (a bool, number or string), as two equal values
// can't be told apart. So two structs whose fields are all nil, or that hold
// different slices, are new collectors, not the same one.
// Pointers and slices to zero-size types, empty slices and nil values (nil
// pointers, maps, functions and so on, untyped nil too) never share state:
// Go may give every such value the same address, or none, so two new ones
// can look the same.
func sameCollector(a, b any) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if !va.IsValid() || !vb.IsValid() || va.Type() != vb.Type() {
		return false
	}
	return compareParts(va, vb) != differ
}

// sameness is how two parts of collectors compare.
type sameness int

const (
	differ sameness = iota // no shared state, and not equal plain values
	equal                  // equal plain values, sharing no state
	shared                 // the same state (the same address)
)

// compareParts compares two values of the same type for sameCollector.
func compareParts(va, vb reflect.Value) sameness {
	switch va.Kind() {
	case reflect.Pointer, reflect.Slice:
		if va.IsNil() || vb.IsNil() || va.Type().Elem().Size() == 0 || (va.Kind() == reflect.Slice && (va.Len() == 0 || vb.Len() == 0)) {
			return differ
		}
		return sharedIf(va.Pointer() == vb.Pointer())
	case reflect.Map, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		if va.Pointer() == 0 || vb.Pointer() == 0 {
			return differ
		}
		return sharedIf(va.Pointer() == vb.Pointer())
	case reflect.Interface:
		ea, eb := va.Elem(), vb.Elem()
		if !ea.IsValid() || !eb.IsValid() || ea.Type() != eb.Type() {
			return differ
		}
		return compareParts(ea, eb)
	case reflect.Struct, reflect.Array:
		n, partA, partB := va.Len, va.Index, vb.Index
		if va.Kind() == reflect.Struct {
			n, partA, partB = va.NumField, va.Field, vb.Field
		}
		all := equal
		for i := range n() {
			switch compareParts(partA(i), partB(i)) {
			case shared:
				return shared
			case differ:
				all = differ
			}
		}
		return all
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		// NaN floats compare as different, even to themselves.
		if va.Equal(vb) {
			return equal
		}
	}
	return differ
}

func sharedIf(ok bool) sameness {
	if ok {
		return shared
	}
	return differ
}

// checkResume checks that r's Resume of argv keeps every argument of argv,
// in its order, with the same program first and the task last after "--",
// adds something before them, and changes nothing in argv.
func checkResume(t *testing.T, r agent.Resumer, argv []string) {
	t.Helper()
	before := slices.Clone(argv)
	got := r.Resume(argv)
	if !slices.Equal(argv, before) {
		t.Errorf("Resume changed the command: %q, was %q", argv, before)
	}
	rest := argv
	for _, a := range got {
		if len(rest) > 0 && a == rest[0] {
			rest = rest[1:]
		}
	}
	n := len(got)
	if len(rest) > 0 || n <= len(argv) || got[0] != argv[0] || !slices.Equal(got[n-2:], argv[len(argv)-2:]) {
		t.Errorf("Resume(%q) = %q: want the same command with only the arguments that go on with the session added", argv, got)
	}
}
