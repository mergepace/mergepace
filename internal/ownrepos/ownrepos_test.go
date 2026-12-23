package ownrepos

import (
	"slices"
	"testing"
)

func TestToCheck(t *testing.T) {
	t.Parallel()
	installed := []string{"acme/app", "acme/new", "Octo/tools", "other/public", "zeta/last"}
	for name, c := range map[string]struct {
		mine   []string
		recent bool
		want   []string
	}{
		"a recent list":          {[]string{"ACME/app"}, true, []string{"acme/app", "acme/new", "Octo/tools"}},
		"an old list goes first": {[]string{"zeta/last"}, false, []string{"zeta/last", "Octo/tools", "acme/app", "acme/new", "other/public"}},
		"no list":                {nil, false, []string{"Octo/tools", "acme/app", "acme/new", "other/public", "zeta/last"}},
		"a recent empty list":    {nil, true, []string{"Octo/tools"}},
		"no longer installed":    {[]string{"gone/repo"}, true, []string{"Octo/tools"}},
	} {
		if got := ToCheck(installed, c.mine, "octo", c.recent); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestTheirs(t *testing.T) {
	t.Parallel()
	mine := []string{"acme/docs"}
	for _, c := range []struct {
		repo, perm string
		private    bool
		want       bool
	}{
		{"other/public", "read", false, false},
		{"other/private", "read", true, true},
		{"ACME/docs", "read", false, true},
		{"other/public", "write", false, true},
		{"other/public", "admin", false, true},
		{"other/private", "none", true, false},
		{"other/private", "", true, false},
	} {
		if got := Theirs(c.repo, c.perm, mine, func() bool { return c.private }); got != c.want {
			t.Errorf("Theirs(%s, %q, private %v) = %v, want %v", c.repo, c.perm, c.private, got, c.want)
		}
	}
}
