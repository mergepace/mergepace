package levels

import (
	"testing"

	"github.com/mergepace/mergepace/internal/recovery"
)

func TestHelperValueRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range [][2]string{{"rules", ""}, {"hosted", ""}, {"model", "c-1"}, {"agent", "l-2"}} {
		v := HelperValue(tc[0], tc[1])
		if h, c := SplitHelper(v); h != tc[0] || c != tc[1] {
			t.Errorf("%v → %q → %s/%s", tc, v, h, c)
		}
		if !helperOK(v) {
			t.Errorf("%q refused", v)
		}
	}
	for _, bad := range []string{"model", "model:", "rules:x", "magic", "model:a b"} {
		if helperOK(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if h, c := SplitHelper("model:"); h != string(recovery.HelperRules) || c != "" {
		t.Errorf("a model helper with no connection: %s/%s, want rules", h, c)
	}
}

// A stricter recovery.mode above keeps a level below from moving towards
// fix, an unreadable mode counts as tell, never fix, and fewer actions a
// day above caps a higher number below.
func TestRecoveryStricterFloors(t *testing.T) {
	t.Parallel()
	c := Chain{Org: level(orgRef, one(RecoveryMode, setLock(string(recovery.ModeTell), Stricter))), Repo: level(repoRef, one(RecoveryMode, set(string(recovery.ModeFix))))}
	if got := resolveOK(t, c, server()).Get(RecoveryMode); got.Value != string(recovery.ModeTell) {
		t.Fatalf("fix below a stricter tell: %+v", got)
	}
	c = Chain{Org: level(orgRef, one(RecoveryMode, setLock(string(recovery.ModeTell), Stricter))), Repo: level(repoRef, one(RecoveryMode, set(string(recovery.ModeOff))))}
	if got := resolveOK(t, c, server()).Get(RecoveryMode); got.Value != string(recovery.ModeOff) {
		t.Fatalf("off below a stricter tell: %+v", got)
	}
	c = Chain{Repo: level(repoRef, one(RecoveryMode, set("always")))}
	if got := resolveOK(t, c, server()).Get(RecoveryMode); got.Value == string(recovery.ModeFix) {
		t.Fatalf("an unreadable mode resolved to fix: %+v", got)
	}
	c = Chain{Org: level(orgRef, one(RecoveryActions, setLock(3, Stricter))), Repo: level(repoRef, one(RecoveryActions, set(20)))}
	if got := resolveOK(t, c, server()).Get(RecoveryActions); got.Value != 3 {
		t.Fatalf("20 actions below a stricter 3: %+v", got)
	}
}
