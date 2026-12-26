package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// skillsSpecKind is a launcher kind with a Spec of its own.
type skillsSpecKind struct {
	*launcher.Fake
	puts bool
}

func (k skillsSpecKind) Spec() integration.Spec {
	return integration.Spec{Name: k.KindName, Title: k.KindName, Area: integration.AreaLauncher, PutsSkills: k.puts}
}

// The Agents page says "Skills are told, not put in place." only on a
// launcher whose kind doesn't run the agent itself (#180): not on one that
// puts skills in place, and not on a kind that says nothing.
func TestSkillsToldOnlyForLaunchersMergepaceDoesNotRun(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	app.Launch.Kinds.Register(skillsSpecKind{&launcher.Fake{KindName: "told"}, false})
	app.Launch.Kinds.Register(skillsSpecKind{&launcher.Fake{KindName: "placed"}, true})
	app.Launch.Kinds.Register(&launcher.Fake{KindName: "nospec"})
	for kind, want := range map[string]bool{"told": true, "placed": false, "nospec": false, "missing": false} {
		if got := app.skillsTold(kind); got != want {
			t.Errorf("%s: skillsTold = %v, want %v", kind, got, want)
		}
	}
}

// The Agents page's row of a launcher that only tells skills carries the
// line (SkillsTold), and one that puts them in place doesn't.
func TestSkillsToldOnLauncherRows(t *testing.T) {
	t.Parallel()
	app, u, db := launcherServer(t)
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db}
	app.Launch.Kinds.Register(skillsSpecKind{&launcher.Fake{KindName: "told"}, false})
	app.Launch.Kinds.Register(skillsSpecKind{&launcher.Fake{KindName: "placed"}, true})
	const repo = "acme/app"
	db.saved["l-t"] = launcher.Launcher{ID: "l-t", Repo: repo, Kind: "told", Role: launcher.RoleBuilder}
	db.saved["l-p"] = launcher.Launcher{ID: "l-p", Repo: repo, Kind: "placed", Role: launcher.RoleBuilder}
	rows, err := app.agentStatuses(repo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range rows {
		if r.IsLauncher {
			got[r.Name] = r.SkillsTold
		}
	}
	if len(got) != 2 || !got["l-t"] || got["l-p"] {
		t.Fatalf("SkillsTold by launcher: %v, want only l-t", got)
	}
	// On the page: the line once, under the told launcher's row only.
	_, body := get(t, http.DefaultClient, strings.TrimSuffix(u, "/api/v1/launchers")+"/r/acme/app/agents")
	i, j := strings.Index(body, `id="launcher-l-t"`), strings.Index(body, `id="launcher-l-p"`)
	const line = "Skills are told, not put in place."
	at := strings.Index(body, line)
	if strings.Count(body, line) != 1 || i < 0 || j < 0 || at < i || (j > i && at > j) {
		t.Fatalf("the page should say %q once, on l-t's row (l-t at %d, l-p at %d):\n%s", line, i, j, body)
	}
}
