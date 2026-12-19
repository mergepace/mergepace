package levels

import (
	"fmt"
	"slices"
)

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

// rankedDef is a choice setting whose values are ranked, strictest first
// (order): a value Mergepace can't read counts as clean makes it (never as
// not set), and a "stricter" level above lets the levels below move only
// towards order's first value.
func rankedDef(s Setting, name, today, allowed, stricterWay string, order []string, clean func(string) string) Def {
	return Def{Setting: s, Name: name, Today: today, allowed: allowed, StricterWay: stricterWay, zero: "",
		ok:      func(v any) bool { return slices.Contains(order, v.(string)) },
		fix:     func(v any) any { return clean(v.(string)) },
		combine: func(floor, v any) any { return lowerRank(order, floor.(string), v.(string)) }}
}
