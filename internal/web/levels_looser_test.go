package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// looserOf is the "looser" lines of a level change's answer.
func looserOf(out map[string]any) []string {
	l, _ := out["looser"].([]any)
	lines := make([]string, len(l))
	for i, x := range l {
		lines[i], _ = x.(string)
	}
	return lines
}

// lastSummary is the one line of the last change saved, as history and the
// audit row keep it.
func lastSummary(t *testing.T, fl *apiLevels) string {
	t.Helper()
	s := fl.savesMade()
	if len(s) == 0 {
		t.Fatal("nothing saved")
	}
	return s[len(s)-1].changes[0].Summary
}

// Every level change that makes something looser answers its "Looser:"
// lines and keeps them in the audit row: a PUT, a DELETE ("use the level
// above's value") and a restore, at a repository's level (#3071). One that
// makes nothing looser answers none.
func TestLevelsAPILooserLinesRepo(t *testing.T) {
	t.Parallel()
	h, fl := repoLevelsSite(t)
	const url = "/api/v1/levels/settings/mode?repo=acme/app"
	const looser = `Looser: “Who merges” was "Watch only" (from this repository), now "Full" (from this repository).`

	// Full (the server's) → Watch only: stricter, no lines.
	code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, settings.ModeWatch, 0))
	if code != http.StatusOK || out["looser"] != nil {
		t.Fatalf("Full → Watch only: %d %v", code, out)
	}
	if sum := lastSummary(t, fl); strings.Contains(sum, "Looser:") {
		t.Errorf("Full → Watch only: audit line %q has Looser: lines", sum)
	}

	// Watch only → Full: looser, answered and recorded.
	code, out, _ = levelsCall(t, h, http.MethodPut, url, putBody(t, settings.ModeFull, 1))
	if code != http.StatusOK || out["message"] != "Saved." {
		t.Fatalf("Watch only → Full: %d %v", code, out)
	}
	if got := looserOf(out); len(got) != 1 || got[0] != looser {
		t.Errorf("Watch only → Full: looser %q, want %q", got, looser)
	}
	if sum, want := lastSummary(t, fl), "Who merges: changed for repository acme/app. "+looser; sum != want {
		t.Errorf("Watch only → Full: audit line %q, want %q", sum, want)
	}

	// The same value again: nothing gets looser.
	if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, settings.ModeFull, 2)); code != http.StatusOK || out["looser"] != nil {
		t.Errorf("Full → Full: %d %v", code, out)
	}

	// Restore Watch only: stricter, no lines.
	fl.mu.Lock()
	fl.history["repo|"+apiRepo.ID+"|mode"] = []store.HistoryEntry{{Version: 3, ValueBefore: settings.ModeWatch, LockBefore: levels.Open}}
	fl.mu.Unlock()
	code, out, _ = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/mode/restore?repo=acme/app", `{"version": 3}`)
	if code != http.StatusOK || out["looser"] != nil || out["value"] != settings.ModeWatch {
		t.Fatalf("restore Watch only: %d %v", code, out)
	}
	if sum := lastSummary(t, fl); sum != "Who merges: restored the version before for repository acme/app." {
		t.Errorf("restore Watch only: audit line %q", sum)
	}

	// Restore Full: looser.
	fl.mu.Lock()
	fl.history["repo|"+apiRepo.ID+"|mode"] = []store.HistoryEntry{{Version: 4, ValueBefore: settings.ModeFull, LockBefore: levels.Open}}
	fl.mu.Unlock()
	code, out, _ = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/mode/restore?repo=acme/app", `{"version": 4}`)
	if code != http.StatusOK || out["message"] != "Restored the previous version." {
		t.Fatalf("restore Full: %d %v", code, out)
	}
	if got := looserOf(out); len(got) != 1 || got[0] != looser {
		t.Errorf("restore Full: looser %q, want %q", got, looser)
	}
	if sum, want := lastSummary(t, fl), "Who merges: restored the version before for repository acme/app. "+looser; sum != want {
		t.Errorf("restore Full: audit line %q, want %q", sum, want)
	}

	// Watch only, then DELETE: the server's Full applies again, looser.
	if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, settings.ModeWatch, 5)); code != http.StatusOK {
		t.Fatalf("Full → Watch only again: %d %v", code, out)
	}
	code, out, _ = levelsCall(t, h, http.MethodDelete, url+"&version=6", "")
	if code != http.StatusOK {
		t.Fatalf("DELETE: %d %v", code, out)
	}
	want := `Looser: “Who merges” was "Watch only" (from this repository), now "Full" (from this server's settings).`
	if got := looserOf(out); len(got) != 1 || got[0] != want {
		t.Errorf("DELETE: looser %q, want %q", got, want)
	}
	if sum := lastSummary(t, fl); !strings.HasSuffix(sum, " "+want) {
		t.Errorf("DELETE: audit line %q, want it to end with %q", sum, want)
	}
}

// At an organization's and a project's level the lines compare the value
// in force at that level; the merge rules use the same lines.
func TestLevelsAPILooserLinesAbove(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)

	const orgURL = "/api/v1/levels/settings/merge.max_per_hour?org=acme"
	if code, out, _ := levelsCall(t, h, http.MethodPut, orgURL, putBody(t, 2, 0), signedIn); code != http.StatusOK {
		t.Fatalf("org 2 an hour: %d %v", code, out)
	}
	code, out, _ := levelsCall(t, h, http.MethodPut, orgURL, putBody(t, 5, 1), signedIn)
	want := "Looser: “Merges an hour” was 2 an hour (from workspace acme), now 5 an hour (from workspace acme)."
	if code != http.StatusOK || len(looserOf(out)) != 1 || looserOf(out)[0] != want {
		t.Errorf("org 2 → 5 an hour: %d %q, want %q", code, looserOf(out), want)
	}
	if sum := lastSummary(t, fl); !strings.HasSuffix(sum, " "+want) {
		t.Errorf("org 2 → 5 an hour: audit line %q", sum)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, orgURL, putBody(t, 1, 2), signedIn); code != http.StatusOK || out["looser"] != nil {
		t.Errorf("org 5 → 1 an hour: %d %v", code, out)
	}

	// Merge rules at the repository: Nothing → Everything is looser.
	const mergeURL = "/api/v1/levels/settings/merge?repo=acme%2Fapp"
	if code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeNothing), 0), signedIn); code != http.StatusOK {
		t.Fatalf("project Nothing: %d %v", code, out)
	}
	code, out, _ = levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeEverything), 1), signedIn)
	got := looserOf(out)
	if code != http.StatusOK || len(got) == 0 {
		t.Fatalf("project Nothing → Everything: %d %v", code, out)
	}
	for _, l := range got {
		if !strings.HasPrefix(l, "Looser: ") {
			t.Errorf("project Nothing → Everything: line %q", l)
		}
	}
	if sum := lastSummary(t, fl); !strings.Contains(sum, got[0]) {
		t.Errorf("project Nothing → Everything: audit line %q lacks %q", sum, got[0])
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeNothing), 2), signedIn); code != http.StatusOK || out["looser"] != nil {
		t.Errorf("project Everything → Nothing: %d %v", code, out)
	}
}

// When the value in force can't be worked out, the change counts as looser
// (fail closed), never as safe.
func TestLevelsLooserFailsClosed(t *testing.T) {
	t.Parallel()
	app := &Server{}
	c := &levelCall{ref: levels.Ref{Kind: levels.Server}}
	d, _ := levels.Lookup(levels.Mode)
	if got := app.inForceLooser(c, d, store.Change{Setting: levels.Mode, Op: store.SetValue, Value: settings.ModeFull}); len(got) != 1 || got[0] != inForceLooserText {
		t.Errorf("a level that isn't one: %q, want %q", got, inForceLooserText)
	}
	ck := &checkedChange{looser: []string{"Looser: a."}, inForce: []string{"Looser: a.", "Looser: b."}}
	if got := ck.allLooser(); len(got) != 2 || got[0] != "Looser: a." || got[1] != "Looser: b." {
		t.Errorf("allLooser: %q, want each line once", got)
	}
}

// A level above holding a value Mergepace can't use is passed over: the
// change is still compared with what then applies, never shown as safe.
func TestLevelsAPILooserUnusableAbove(t *testing.T) {
	t.Parallel()
	h, fl := repoLevelsSite(t)
	const url = "/api/v1/levels/settings/mode?repo=acme/app"
	if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, settings.ModeWatch, 0)); code != http.StatusOK {
		t.Fatalf("Watch only: %d %v", code, out)
	}
	// The workspace sets a value on it Mergepace can't use (its save moves
	// the setting's version to 2).
	fl.putWorkspace(levels.Mode, 42, "")
	code, out, _ := levelsCall(t, h, http.MethodDelete, url+"&version=2", "")
	if code != http.StatusOK || len(looserOf(out)) == 0 {
		t.Errorf("unusable above: %d %v, want Looser: lines", code, out)
	}
}
