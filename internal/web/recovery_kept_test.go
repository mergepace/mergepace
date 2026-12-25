package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Fix mode: after a check that acted, a person-only check keeps the cause
// and what Mergepace did, never the action as one to do again (#284): no
// Hand it out again button for what was handed out, and Undo stays for a
// paused connection. The Why still says what the helper picked (#297).
func TestRecoveryKeptCauseKeepsWhatWasDone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, action, target, did string
		undo                      string
	}{
		{"handed out", string(recovery.HandOutAgain), "#5", "handed out #5 again", ""},
		{"paused", string(recovery.PauseConnection), "builder", "paused builder", "l-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
			s, db := recoveryServer(t, &now, asker)
			s.Events = &events.Log{}
			cfg := dueCfg
			cfg.Recovery.Mode = string(recovery.ModeFix)
			s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) { return cfg, nil }}
			repo := "acme/kept-act"
			review := stuck.Item{Kind: stuck.ReviewWaiting, Ref: "PR #12", Since: now.Add(-2 * time.Hour)}
			var earlier recovery.Facts
			savedfacts.AddStuck(&earlier, []stuck.Item{review})
			opened := now.Add(-40 * time.Minute)
			if c.undo != "" {
				s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherPaused, Agent: recoveryWho, Launcher: c.undo, At: opened.Add(time.Second)})
			}
			db.checks = append(db.checks, store.RecoveryCheck{ID: 1, Repo: repo, Opened: opened, Closed: opened.Add(time.Minute), Due: opened.Add(30 * time.Minute),
				StuckKey: recovery.StuckKey(earlier), Helper: string(recovery.HelperHosted),
				Answer: `{"cause":"The builder keeps failing.","action":"` + c.action + `","target":"` + c.target + `","sure":"high"}`,
				Action: c.action, Target: c.target, Sure: "high", Decision: "act", Result: c.did,
				Told: `Stuck. Suggested by the test model: “The builder keeps failing.” Mergepace did: ` + c.did + `.`})

			items := []stuck.Item{review, {Kind: stuck.NeedsAnswer, Ref: "#9", Since: now.Add(-time.Hour)}}
			s.recoveryNote(context.Background(), repo, &dispatch.RepoFacts{}, nil, nil, nil, func() []stuck.Item { return items })
			settleBackground(t, s)
			if len(asker.asked) != 0 || len(db.checks) != 2 || db.checks[1].Helper != string(recovery.HelperRules) {
				t.Fatalf("asked %d, checks %+v: want one person check by the rules", len(asker.asked), db.checks)
			}
			n := s.recoveryNeedFor(context.Background(), repo)
			if n == nil || n.Cause != "The builder keeps failing." || n.Did != c.did || n.Undo != c.undo || n.Action != c.action || n.Target != c.target {
				t.Fatalf("Needs-you item %+v: want the cause, did %q, undo %q, and the pick %s %s", n, c.did, c.undo, c.action, c.target)
			}
			n.HandOut = true // as a viewer who may hand out would see it: Did still stops it
			if b := (liveData{Repo: repo}).recoveryButton(*n); b != nil && strings.Contains(b.Label, "Hand it out again") {
				t.Fatalf("button %q for what was done already", b.Label)
			}
			row := (liveData{Repo: repo}).recoveryRow(*n)
			if why := string(row.Fold.Extra); !strings.Contains(why, "Picked: "+recoveryActionWords(c.action, c.target)) || strings.Contains(why, "Picked: ask a person") {
				t.Fatalf("Why %q: want the helper's own pick", why)
			}
			// The told line on another copy reads what was done, not the
			// kept-cause record.
			s2, _ := recoveryServer(t, &now, asker)
			s2.Recovery.Store = db
			if got := s2.recoveryHeldLine(context.Background(), repo, db.checks[1].StuckKey, now); !strings.Contains(got, "Mergepace did: "+c.did) {
				t.Fatalf("held line on another copy %q", got)
			}
			s2.recoveryMemory().mu.Lock()
			told, _ := s2.recoveryMemory().told.Get(repo)
			s2.recoveryMemory().mu.Unlock()
			if told.did != c.did {
				t.Fatalf("remembered did %q, want %q", told.did, c.did)
			}
		})
	}
}
