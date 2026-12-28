package levels

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// ci.trusted_statuses set on an organization, or by the workspace on a
// repository, applies to its repositories, nearest first; fewer pairs is the stricter way, so under a
// "stricter" level a lower one can only remove pairs, never add one, and a
// list Mergepace can't read trusts no status (#5914).
func TestTrustedStatusesAcrossLevels(t *testing.T) {
	t.Parallel()
	ci := config.TrustedStatus{Name: "ci", By: "octo-ci"}
	lint := config.TrustedStatus{Name: "lint", By: "octo-ci"}
	deploy := config.TrustedStatus{Name: "deploy", By: "deployer"}
	pinned := config.TrustedStatus{Name: "ci", By: "octo-ci", ByID: 42}
	list := func(l ...config.TrustedStatus) []config.TrustedStatus { return append([]config.TrustedStatus{}, l...) }
	for _, tc := range []struct {
		name string
		c    Chain
		want []config.TrustedStatus
	}{
		{"the server's trusts none", Chain{}, list()},
		{"organization's list", Chain{Org: level(orgRef, one(TrustedStatuses, set(list(ci, lint)))), Repo: level(repoRef, nil)}, list(ci, lint)},
		{"workspace's list over the organization's", Chain{Org: level(orgRef, one(TrustedStatuses, set(list(ci)))),
			Repo: onRepo(one(TrustedStatuses, set(list(lint))), nil)}, list(lint)},
		{"repository adds under an open organization", Chain{Org: level(orgRef, one(TrustedStatuses, set(list(ci)))),
			Repo: level(repoRef, one(TrustedStatuses, set(list(ci, deploy))))}, list(ci, deploy)},
		{"stricter: a repository can only remove", Chain{Org: level(orgRef, one(TrustedStatuses, setLock(list(ci, lint), Stricter))),
			Repo: level(repoRef, one(TrustedStatuses, set(list(ci, deploy))))}, list(ci)},
		{"stricter: the workspace can't add", Chain{Org: level(orgRef, one(TrustedStatuses, setLock(list(ci), Stricter))),
			Repo: onRepo(one(TrustedStatuses, set(list(ci, deploy))), nil)}, list(ci)},
		{"stricter on none: nothing can be trusted below", Chain{Org: level(orgRef, one(TrustedStatuses, setLock(list(), Stricter))),
			Repo: level(repoRef, one(TrustedStatuses, set(list(deploy))))}, list()},
		{"stricter with nothing set above trusts none below", Chain{Org: level(orgRef, one(TrustedStatuses, Entry{Lock: Stricter})),
			Repo: level(repoRef, one(TrustedStatuses, set(list(deploy))))}, list()},
		{"stricter on an account ID: dropping the ID is adding", Chain{Org: level(orgRef, one(TrustedStatuses, setLock(list(pinned), Stricter))),
			Repo: level(repoRef, one(TrustedStatuses, set(list(ci))))}, list()},
		{"locked keeps the list", Chain{Repo: onRepo(one(TrustedStatuses, setLock(list(ci), Locked)), one(TrustedStatuses, set(list(ci, deploy))))}, list(ci)},
		{"a list it can't read trusts none, not the level above's", Chain{Org: level(orgRef, one(TrustedStatuses, set(list(ci)))),
			Repo: level(repoRef, one(TrustedStatuses, set(list(config.TrustedStatus{Name: "", By: "octo-ci"}))))}, list()},
	} {
		got := resolveOK(t, tc.c, server()).Get(TrustedStatuses).Value
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A level can't save a list Mergepace can't use: Validate says what is wrong.
func TestTrustedStatusesValidate(t *testing.T) {
	t.Parallel()
	ok := Level{Ref: orgRef, Settings: one(TrustedStatuses, setLock([]config.TrustedStatus{{Name: "ci", By: "octo-ci"}}, Stricter))}
	if err := ok.Validate(); err != nil {
		t.Errorf("a good list: %v", err)
	}
	bad := Level{Ref: orgRef, Settings: one(TrustedStatuses, set([]config.TrustedStatus{{Name: "ci", By: "not an account"}}))}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "isn't an account name") {
		t.Errorf("a bad account: %v, want refused with the reason", err)
	}
}

// Adding a trusted status at a level is looser and says so first; removing
// one is not.
func TestTrustedStatusesLooserLine(t *testing.T) {
	t.Parallel()
	ci := config.TrustedStatus{Name: "ci", By: "octo-ci"}
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := Chain{Org: level(orgRef, one(TrustedStatuses, set([]config.TrustedStatus{ci}))), Repo: level(repoRef, nil)}
	lines, err := SettingLooser(TrustedStatuses, before, after, server())
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Looser: “Test statuses you trust”: 1 status is added") || !strings.Contains(lines[0], "`ci by octo-ci`") {
		t.Errorf("adding one: %q, want one Looser line naming it", lines)
	}
	lines, err = SettingLooser(TrustedStatuses, after, before, server())
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Errorf("removing one: %q, want nothing looser", lines)
	}
}

// A repository's own saved list moves to its level and back (Copy, Overlay),
// and one moved to levels before the setting joined them gets it copied once
// (CopyLater).
func TestTrustedStatusesCopy(t *testing.T) {
	t.Parallel()
	base := config.Default()
	base.Tasks.Label = "agent-ready"
	own := []config.TrustedStatus{{Name: "ci", By: "octo-ci"}}
	st := settings.Settings{Label: "agent-ready", MinAgents: 1, MaxAgents: 2, TargetMergeHours: 2, ClaimMinutes: settings.MinClaimMinutes, TrustedStatuses: &own}
	lvl, err := Copy(repoRef, st, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := lvl.Settings[TrustedStatuses].Value; !reflect.DeepEqual(got, own) {
		t.Errorf("copied %v, want the repository's own %v", got, own)
	}
	back := Overlay(settings.Settings{}, lvl, base)
	if back.TrustedStatuses == nil || !reflect.DeepEqual(*back.TrustedStatuses, own) {
		t.Errorf("overlay gave %v, want %v", back.TrustedStatuses, own)
	}
	if o := Overlay(settings.Settings{TrustedStatuses: &own}, Level{Ref: repoRef}, base); o.TrustedStatuses != nil {
		t.Errorf("a level that sets none follows the server's, got %v", *o.TrustedStatuses)
	}
	if k := KeepHeld(settings.Settings{TrustedStatuses: &own}, settings.Settings{}); k.TrustedStatuses != nil {
		t.Errorf("KeepHeld kept the edited list: %v", *k.TrustedStatuses)
	}

	// None of its own: nothing to copy, it follows the server's.
	st.TrustedStatuses = nil
	if lvl, err := Copy(repoRef, st, base); err != nil || lvl.Settings[TrustedStatuses].IsSet() {
		t.Errorf("no own list: %v, %v", lvl.Settings[TrustedStatuses], err)
	}
	// Trusting none while the server trusts some is a value of its own.
	base.CI.TrustedStatuses = own
	none := []config.TrustedStatus{}
	st.TrustedStatuses = &none
	if lvl, err := Copy(repoRef, st, base); err != nil || !reflect.DeepEqual(lvl.Settings[TrustedStatuses].Value, none) {
		t.Errorf("own empty list under the server's: %v, %v", lvl.Settings[TrustedStatuses], err)
	}
	st.TrustedStatuses = &own
	base.CI.TrustedStatuses = nil
	later := CopyLater(repoRef, st, base, func(Setting) bool { return true })
	if got := later.Settings[TrustedStatuses].Value; !reflect.DeepEqual(got, own) {
		t.Errorf("CopyLater: %v, want %v", got, own)
	}
}
