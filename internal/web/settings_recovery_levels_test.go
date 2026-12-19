package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// Recovery's five settings set on an organization, a project or a
// repository reach the settings in force (effectiveConfig), the helper's
// "model:<id>" read back as the model helper and its connection; the
// server's .mergepace.yml values are the server level's (#153).
func TestRecoverySettingsFromLevels(t *testing.T) {
	t.Parallel()
	file := config.Default()
	file.Recovery = config.Recovery{Mode: "off", Helper: "agent", Connection: "a-1", AfterMinutes: 90, ActionsADay: 7, ChecksAMonth: 40}
	server := serverLevelOf(file)
	for set, want := range map[levels.Setting]any{
		levels.RecoveryMode: "off", levels.RecoveryHelper: "agent:a-1", levels.RecoveryAfter: 90,
		levels.RecoveryActions: 7, levels.RecoveryChecks: 40,
	} {
		if e := server.Settings[set]; e.Value != want {
			t.Errorf("server level %s = %v, want %v", set, e.Value, want)
		}
	}

	type inForce struct {
		mode, helper, conn     string
		after, actions, checks int
	}
	read := func(base config.Config, c levels.Chain) inForce {
		t.Helper()
		eff, err := levels.Resolve(c, serverLevelOf(base))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := effectiveConfig(base, eff)
		if err != nil {
			t.Fatal(err)
		}
		h, conn := out.RecoveryHelper()
		return inForce{out.RecoveryMode(), h, conn, out.RecoveryAfterMinutes(), out.RecoveryActionsADay(), out.RecoveryChecksAMonth()}
	}

	cfg := config.Default()
	if got, want := read(cfg, levels.Chain{Repo: &levels.Level{Ref: levelsRepo}}), (inForce{"tell", "rules", "", 30, 10, 300}); got != want {
		t.Errorf("nothing set: %+v, want %+v", got, want)
	}
	// The server file's values reach a repository with nothing set below.
	if got, want := read(file, levels.Chain{Repo: &levels.Level{Ref: levelsRepo}}), (inForce{"off", "agent", "a-1", 90, 7, 40}); got != want {
		t.Errorf("server file: %+v, want %+v", got, want)
	}

	below := map[levels.Setting]levels.Entry{
		levels.RecoveryMode:    {Value: "fix"},
		levels.RecoveryHelper:  {Value: "model:c-1"},
		levels.RecoveryAfter:   {Value: 45},
		levels.RecoveryActions: {Value: 3},
		levels.RecoveryChecks:  {Value: 20},
	}
	want := inForce{"fix", "model", "c-1", 45, 3, 20}
	for _, at := range []string{"organization", "project", "repository"} {
		lvl := func(ref levels.Ref) *levels.Level { return &levels.Level{Ref: ref, Settings: below} }
		var c levels.Chain
		switch at {
		case "organization":
			c = levels.Chain{Org: lvl(levelsOrg), Repo: &levels.Level{Ref: levelsRepo}}
		case "project":
			c = levels.Chain{Project: lvl(levelsProject), Repo: &levels.Level{Ref: levelsRepo}}
		default:
			c = levels.Chain{Repo: lvl(levelsRepo)}
		}
		if got := read(cfg, c); got != want {
			t.Errorf("set on the %s: %+v, want %+v", at, got, want)
		}
	}
}
