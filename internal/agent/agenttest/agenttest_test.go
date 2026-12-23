package agenttest

import (
	"slices"
	"testing"
)

type ptrCol struct{ n int }
type sliceCol []int
type structCol struct{ xs []int } // not comparable with ==
type valCol struct{ n int }
type zeroCol struct{}
type ifaceCol struct{ v any } // comparable, but == panics when v holds a slice
type nilsCol struct {         // comparable, and == when every field is nil
	p *ptrCol
	m map[string]int
	f func()
}
type mixedCol struct {
	n int
	p *ptrCol
}
type arrCol [2]*ptrCol

func TestSameCollector(t *testing.T) {
	p := &ptrCol{}
	s := sliceCol{1}
	m := map[string]int{}
	fn := func() {}
	tests := []struct {
		name string
		a, b any
		want bool
	}{
		{"same pointer", p, p, true},
		{"new pointer", &ptrCol{}, &ptrCol{}, false},
		{"same slice", s, s, true},
		{"new slice", sliceCol{1}, sliceCol{1}, false},
		{"same map", m, m, true},
		{"non-comparable struct", structCol{xs: []int{1}}, structCol{xs: []int{1}}, false},
		{"equal values", valCol{1}, valCol{1}, true},
		{"different types", &ptrCol{}, valCol{}, false},
		{"pointers to a zero-size type", &zeroCol{}, &zeroCol{}, false},
		{"slices of a zero-size type", []zeroCol{{}}, []zeroCol{{}}, false},
		{"empty slices", []int{}, make([]int, 0), false},
		{"empty slices of a non-zero-size type", sliceCol{}, sliceCol{}, false},
		{"one empty slice", sliceCol{}, sliceCol{1}, false},
		{"typed nil pointers", (*ptrCol)(nil), (*ptrCol)(nil), false},
		{"nil slices", sliceCol(nil), sliceCol(nil), false},
		{"nil maps", map[string]int(nil), map[string]int(nil), false},
		{"nil functions", (func())(nil), (func())(nil), false},
		{"untyped nil", nil, nil, false},
		{"interface holding a slice", ifaceCol{v: []int{1}}, ifaceCol{v: []int{1}}, false},
		{"interface holding equal values", ifaceCol{v: 1}, ifaceCol{v: 1}, true},
		{"interface holding the same pointer", ifaceCol{v: p}, ifaceCol{v: p}, true},
		{"structs with all fields nil", nilsCol{}, nilsCol{}, false},
		{"new pointers to equal contents", &ptrCol{n: 1}, &ptrCol{n: 1}, false},
		{"structs sharing a pointer", nilsCol{p: p}, nilsCol{p: p}, true},
		{"structs sharing a function", nilsCol{f: fn}, nilsCol{f: fn}, true},
		{"structs sharing a map", nilsCol{m: m}, nilsCol{m: m}, true},
		{"struct holding the same slice", structCol{xs: s}, structCol{xs: s}, true},
		{"equal numbers, new pointers", mixedCol{1, &ptrCol{}}, mixedCol{1, &ptrCol{}}, false},
		{"equal numbers, nil pointers", mixedCol{n: 1}, mixedCol{n: 1}, false},
		{"equal numbers, same pointer", mixedCol{1, p}, mixedCol{1, p}, true},
		{"arrays of nil pointers", arrCol{}, arrCol{}, false},
		{"arrays sharing a pointer", arrCol{nil, p}, arrCol{nil, p}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panicked: %v", r)
				}
			}()
			if got := sameCollector(tc.a, tc.b); got != tc.want {
				t.Errorf("sameCollector = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSkipsAll(t *testing.T) {
	tests := []struct {
		args []string
		want []string
	}{
		{[]string{"--permission-mode", "acceptEdits", "--allowedTools", "Read,Edit,Bash"}, nil},
		{[]string{"--sandbox", "workspace-write", "-c", "sandbox_workspace_write.network_access=true"}, nil},
		{[]string{"--model", "none"}, nil},
		// Single arguments.
		{[]string{"--dangerously-skip-permissions"}, []string{"--dangerously-skip-permissions"}},
		{[]string{"--yolo"}, []string{"--yolo"}},
		// Pairs: the option, then a separate skip-all value.
		{[]string{"--permission-mode", "bypassPermissions"}, []string{"--permission-mode bypassPermissions"}},
		{[]string{"--permission-mode", "skip"}, []string{"--permission-mode skip"}},
		{[]string{"--ask-for-approval", "never"}, []string{"--ask-for-approval never"}},
		{[]string{"--sandbox", "off"}, []string{"--sandbox off"}},
		// With "=".
		{[]string{"--permission-mode=bypassPermissions"}, []string{"--permission-mode=bypassPermissions"}},
		{[]string{"--approval-policy=never"}, []string{"--approval-policy=never"}},
		// A key=value setting.
		{[]string{"-c", "approval_policy=never"}, []string{"approval_policy=never"}},
		{[]string{"-c", `sandbox_mode="danger-full-access"`}, []string{`sandbox_mode="danger-full-access"`}},
		// The value of a harmless option isn't read as an option.
		{[]string{"--append", "--sandbox", "workspace-write"}, nil},
	}
	for _, tc := range tests {
		if got := skipsAll(tc.args); !slices.Equal(got, tc.want) {
			t.Errorf("skipsAll(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}
