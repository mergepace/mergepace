package route

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// securityTrust is the after-blocks fake as an IssueTrust: every issue's
// task label was added by a writer, and its security label by setter.
// Permission answers perm, and an error for a login it doesn't list.
type securityTrust struct {
	*stateFake
	setter   string
	perm     map[string]string
	addersOf map[int]int // label event reads per issue
	failRead bool        // the label events can't be read
}

func (s *securityTrust) LabelAdders(_ context.Context, _, _ string, n int) (map[string][]string, error) {
	s.addersOf[n]++
	if s.failRead {
		return nil, errors.New("events unreadable")
	}
	out := map[string][]string{strings.ToLower(config.Default().Tasks.Label): {"wren"}}
	if s.setter != "" {
		out[SecurityLabel] = []string{s.setter}
	}
	return out, nil
}

func (s *securityTrust) Permission(_ context.Context, _, _, login string) (string, int64, error) {
	p, ok := s.perm[login]
	if !ok {
		return "", 0, errors.New("access unreadable")
	}
	return p, 0, nil
}

// #1381: a security label moves a pull request up only when an account
// with write access added it. One added by an account with triage or read
// access, by an app's account, by someone whose access can't be read, or
// whose label events can't be read, moves nothing (fail closed).
func TestSecurityLabelNeedsWriter(t *testing.T) {
	t.Parallel()
	perm := map[string]string{"wren": "write", "mae": "maintain", "tia": "triage", "rae": "read", "mergepace-app[bot]": "write"}
	for _, c := range []struct {
		name, setter, author string
		failRead             bool
		want                 bool
	}{
		{name: "writer", setter: "wren", want: true},
		{name: "maintainer", setter: "mae", want: true},
		{name: "writer, owner's issue", setter: "wren", author: "OWNER", want: true},
		{name: "triage", setter: "tia"},
		{name: "triage, owner's issue", setter: "tia", author: "OWNER"},
		{name: "read", setter: "rae"},
		{name: "app's account", setter: "mergepace-app[bot]"},
		{name: "access unreadable", setter: "ghost"},
		{name: "events unreadable, owner's issue", setter: "wren", author: "OWNER", failRead: true},
	} {
		f := afterBlocksFake(nil)
		f.issues[0].Labels = []github.Label{{Name: "Security"}}
		for i := range f.issues {
			f.issues[i].AuthorAssociation = c.author
		}
		src := &securityTrust{stateFake: &stateFake{fake: f, states: map[int]string{}, missing: map[int]bool{}},
			setter: c.setter, perm: perm, addersOf: map[int]int{}, failRead: c.failRead}
		r := newRouter(t, f)
		r.Src = src
		q, err := r.Queue(context.Background(), "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := q.Security[7]; got != c.want || len(q.Security) > 1 {
			t.Errorf("%s: security %v, want #7: %v", c.name, q.Security, c.want)
		}
		// The events read for the task label are used again: one read
		// per issue at most, and none for an owner's issue without the
		// security label.
		for n, reads := range src.addersOf {
			if reads > 1 || (c.author == "OWNER" && n != 30) {
				t.Errorf("%s: issue #%d's label events read %d times", c.name, n, reads)
			}
		}
	}
}
