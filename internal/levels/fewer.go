package levels

import "fmt"

// fewerDef is a whole-number setting from 1 to most where fewer is
// stricter: a value out of range counts as 1 (the strictest, never as not
// set), a "stricter" level above caps the levels below, and unset is the
// floor when nothing at or above it sets a value.
func fewerDef(s Setting, name string, most, unset int) Def {
	return Def{Setting: s, Name: name, Today: "none: new",
		allowed:     fmt.Sprintf("a whole number from 1 to %d", most),
		StricterWay: "fewer: lower levels can only lower it", zero: 0,
		ok:      func(v any) bool { n := v.(int); return n >= 1 && n <= most },
		fix:     func(any) any { return 1 },
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }, unsetFloor: unset}
}
