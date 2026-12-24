package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// #568: for each registered app_errors setting, a stricter level above keeps a level
// below from moving looser but lets it move stricter, a lock holds, and a
// value Mergepace can't read counts as the strictest, never as not set.
func TestAppErrorsLevels(t *testing.T) {
	t.Parallel()
	for _, s := range []Setting{AppErrorsAct, AppErrorsHelperSees, AppErrorsTasksIn} {
		order := appErrorsOrder(s)
		strictest, loosest := order[0], order[len(order)-1]
		if d, ok := Lookup(s); !ok || !d.CanBeStricter() {
			t.Fatalf("%s: not a setting with a stricter direction", s)
		}
		if got := resolveOK(t, Chain{}, server()).Get(s); got.Value != strictest || got.From != serverRef {
			t.Errorf("%s: default %+v, want %s from the server", s, got, strictest)
		}
		// Stricter above: a looser value below doesn't hold.
		c := Chain{Org: level(orgRef, one(s, setLock(strictest, Stricter))), Repo: level(repoRef, one(s, set(loosest)))}
		if got := resolveOK(t, c, server()).Get(s); got.Value != strictest {
			t.Errorf("%s: %s below a stricter %s: %+v", s, loosest, strictest, got)
		}
		// Stricter above a looser value: the level below may go stricter.
		c = Chain{Org: level(orgRef, one(s, setLock(loosest, Stricter))), Repo: level(repoRef, one(s, set(strictest)))}
		if got := resolveOK(t, c, server()).Get(s); got.Value != strictest {
			t.Errorf("%s: %s below a stricter %s: %+v", s, strictest, loosest, got)
		}
		// Locked holds, either way.
		for _, top := range []string{strictest, loosest} {
			below := strictest
			if top == strictest {
				below = loosest
			}
			c = Chain{Project: level(projectRef, one(s, setLock(top, Locked))), Repo: level(repoRef, one(s, set(below)))}
			if got := resolveOK(t, c, server()).Get(s); got.Value != top || got.LockedBy == nil || *got.LockedBy != projectRef {
				t.Errorf("%s: %s below a locked %s: %+v", s, below, top, got)
			}
		}
		// A value it can't read counts as the strictest, even under a looser
		// level above.
		c = Chain{Org: level(orgRef, one(s, set(loosest))), Repo: level(repoRef, one(s, set("whatever")))}
		if got := resolveOK(t, c, server()).Get(s); got.Value != strictest {
			t.Errorf("%s: an unreadable value resolved to %+v, want %s", s, got, strictest)
		}
		// The level's own check names what is allowed.
		l := Level{Ref: repoRef, Settings: one(s, set("whatever"))}
		if err := l.Validate(); err == nil || !strings.Contains(err.Error(), strings.Join(order[:len(order)-1], ", ")) {
			t.Errorf("%s: Validate %v", s, err)
		}
	}
	// ask sits between off and fix.
	c := Chain{Org: level(orgRef, one(AppErrorsAct, setLock(config.AppErrorsAsk, Stricter))), Repo: level(repoRef, one(AppErrorsAct, set(config.AppErrorsFix)))}
	if got := resolveOK(t, c, server()).Get(AppErrorsAct); got.Value != config.AppErrorsAsk {
		t.Errorf("fix below a stricter ask: %+v", got)
	}
}

// #568: a move that makes an app_errors setting looser lists it first, as
// a "Looser:" line; one that makes it stricter doesn't.
func TestAppErrorsLooserPreview(t *testing.T) {
	t.Parallel()
	before := Chain{
		Org:  level(orgRef, nil),
		Repo: level(repoRef, nil),
		Project: level(clientXRef, map[Setting]Entry{
			AppErrorsAct: set(config.AppErrorsAsk), AppErrorsTasksIn: set(config.AppErrorsList),
		}),
	}
	after := before
	after.Project = level(projectRef, map[Setting]Entry{
		AppErrorsAct: set(config.AppErrorsFix), AppErrorsTasksIn: set(config.AppErrorsIssues),
	})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`Looser: errors from your app was "ask" (from project Client X), now "fix" (from project Mobile app).`,
		`Looser: where error tasks go was "list" (from project Client X), now "issues" (from project Mobile app).`,
	} {
		if !slices.Contains(p.Lines, want) {
			t.Errorf("missing %q in:\n%s", want, strings.Join(p.Lines, "\n"))
		}
	}
	back, err := MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range back.Lines {
		if strings.HasPrefix(l, "Looser:") && strings.Contains(l, "error") {
			t.Errorf("a stricter move shows %q", l)
		}
	}
}

// #568: only an organization admin sets helper_sees to text, whatever
// their role in the repository; names, and the other settings, need no
// organization admin. A value Mergepace would read as text counts too.
func TestAppErrorsTextNeedsOrgAdmin(t *testing.T) {
	t.Parallel()
	for _, v := range []any{"text", " TEXT "} {
		if err := AppErrorsChangeError(AppErrorsHelperSees, v, false); err == nil || err.Error() != config.AppErrorsNeedsOrgAdmin {
			t.Errorf("%q by a repository admin: %v", v, err)
		}
		if err := AppErrorsChangeError(AppErrorsHelperSees, v, true); err != nil {
			t.Errorf("%q by an organization admin: %v", v, err)
		}
	}
	for _, tc := range []struct {
		s Setting
		v any
	}{{AppErrorsHelperSees, "names"}, {AppErrorsHelperSees, "garbled"}, {AppErrorsHelperSees, nil}, {AppErrorsAct, "fix"}, {AppErrorsTasksIn, "issues"}, {RecoveryMode, "text"}} {
		if err := AppErrorsChangeError(tc.s, tc.v, false); err != nil {
			t.Errorf("%s = %v by a repository admin: %v", tc.s, tc.v, err)
		}
	}
}

// #577: helper_sees is a setting at every level now that every save path
// asks AppErrorsChangeError; a value it can't read is names, and Validate
// names what is allowed.
func TestAppErrorsHelperSeesRegistered(t *testing.T) {
	t.Parallel()
	d, ok := Lookup(AppErrorsHelperSees)
	if !ok || !slices.ContainsFunc(Defs(), func(d Def) bool { return d.Setting == AppErrorsHelperSees }) {
		t.Fatalf("%s isn't a setting", AppErrorsHelperSees)
	}
	if !d.CanBeStricter() {
		t.Fatalf("%s has no stricter direction", AppErrorsHelperSees)
	}
	for _, ref := range []Ref{orgRef, projectRef, repoRef} {
		l := Level{Ref: ref, Settings: one(AppErrorsHelperSees, set(config.AppErrorsText))}
		if err := l.Validate(); err != nil {
			t.Errorf("text at %v: %v", ref, err)
		}
	}
	c := Chain{Repo: level(repoRef, one(AppErrorsHelperSees, set("NAMES or so")))}
	if got := resolveOK(t, c, server()).Get(AppErrorsHelperSees); got.Value != config.AppErrorsNames {
		t.Errorf("an unreadable value resolved to %+v, want names", got)
	}
}
