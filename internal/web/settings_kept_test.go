package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// keptLevels is a fakeLevels whose chains carry a saved row the one-time
// copy gave up (store.StoredChain.Kept), as store.DB.ReadChain gives it.
type keptLevels struct {
	*fakeLevels
	mu   sync.Mutex
	kept *store.KeptRow
}

func (k *keptLevels) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	c, err := k.fakeLevels.ReadChain(ctx, r)
	if err == nil {
		k.mu.Lock()
		c.Kept = k.kept
		k.mu.Unlock()
	}
	return c, err
}

func (k *keptLevels) setKept(row *store.KeptRow) {
	k.mu.Lock()
	k.kept = row
	k.mu.Unlock()
	k.bump()
}

// givenUpRow is acme/app's saved row as the copy gave it up: its own merge
// rules (nobody merges), stricter than the server's and the
// organization's.
func givenUpRow(app *Server) *store.KeptRow {
	st := settings.From("acme/app", app.Settings.Base)
	st.Host, st.RepoID = "github.com", "9"
	never := levelsNever
	st.Merge = &never
	return &store.KeptRow{Name: "acme/app", SavedSettings: store.SavedSettings{Settings: st, Version: 3}}
}

// A repository whose saved settings the one-time copy gave up keeps them
// in force once the copy is done (#2838): it merges by its own stricter
// rules, not by the looser ones above it, and a value set at its level
// since wins over the row's. Once a later start copies the row, the level
// holds the same rules.
func TestLevelsGivenUpRowStaysInForce(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	kl := &keptLevels{fakeLevels: fl}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return kl })
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
	ask := func(when string) map[string]any {
		t.Helper()
		app.LevelsChanged()
		code, out := canMerge(t, srv.URL, 42)
		if code != http.StatusOK {
			t.Fatalf("can_merge %s: %d %v", when, code, out)
		}
		return out
	}
	if out := ask("with nothing kept"); out["allowed"] != true {
		t.Fatalf("the organization's rules: %v, want allowed", out)
	}
	kl.setKept(givenUpRow(app))
	if out := ask("given up"); out["allowed"] != false || outcomeKind(out) != mergerule.Never {
		t.Fatalf("given-up row with stricter rules: %v, want never (its own rules)", out)
	}
	// A row saved for another repository's ID isn't this one's.
	other := givenUpRow(app)
	other.Settings.RepoID = "10"
	kl.setKept(other)
	if out := ask("another repository's row"); out["allowed"] != true {
		t.Fatalf("another repository's given-up row: %v, want the organization's rules", out)
	}
	// Set at the level since: the level's own value wins.
	kl.setKept(givenUpRow(app))
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsReviewer})
	if out := ask("set at the level"); out["allowed"] != false || outcomeKind(out) != mergerule.ReviewerAgent {
		t.Fatalf("level set since: %v, want a reviewer agent", out)
	}
	// Copied at a later start: the level holds the row's rules.
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsNever})
	kl.setKept(nil)
	if out := ask("copied"); out["allowed"] != false || outcomeKind(out) != mergerule.Never {
		t.Fatalf("after the copy: %v, want never", out)
	}
}

// cantCopy is acme/app's given-up row with a value levels.Copy refuses (a
// claim shorter than any a level may hold).
func cantCopy(app *Server) *store.KeptRow {
	k := givenUpRow(app)
	k.Settings.ClaimMinutes = 1
	return k
}

// A given-up row this copy can't use (it can't be read, names no
// repository ID, or can't be put at a level as it is) stops every decision
// for its repository: nothing merges and no work is handed out (fail
// closed, #2838), and the answer says what unblocks it.
func TestLevelsGivenUpRowUnreadableFailsClosed(t *testing.T) {
	t.Parallel()

	noID := func(app *Server) *store.KeptRow {
		k := givenUpRow(app)
		k.Settings.Host, k.Settings.RepoID = "", ""
		return k
	}
	for name, tc := range map[string]struct {
		row  func(*Server) *store.KeptRow
		next string // the next step it says
	}{
		"unreadable": {func(*Server) *store.KeptRow {
			return &store.KeptRow{Name: "acme/app", SavedSettings: store.SavedSettings{Version: 2, Unreadable: true}}
		}, "Run the version of Mergepace that saved them"},
		"no ID":           {noID, "then restart Mergepace"},
		"can't be copied": {cantCopy, "in the server's settings"},
	} {
		row := tc.row
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, fl, _ := levelsSite(t)
			kl := &keptLevels{fakeLevels: fl}
			app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return kl })
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
			kl.setKept(row(app))
			app.LevelsChanged()
			code, out := canMerge(t, srv.URL, 42)
			if why := str(out["why"]); code != http.StatusOK || out["allowed"] != false || out["merge_with"] != nil || !strings.Contains(why, "can't use this repository's settings") || !strings.Contains(why, tc.next) {
				t.Fatalf("can_merge: %d %v, want refused, saying the settings can't be used", code, out)
			}
			res, err := app.Router.Next(context.Background(), "acme/app", "builder-1")
			if res.Task != nil || res.Lease != nil || err == nil && res.Status != route.Wait {
				t.Fatalf("next_task: %+v %v, want nothing handed out", res, err)
			}
		})
	}
}

// A given-up row that can't be put at a level stays read-only for the
// settings levels hold, saying what unblocks it (never "try again in a
// minute"), while a save of the others still works (#2838).
func TestLevelsGivenUpRowCantCopyReadOnly(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	fl := heldLevels(app)
	kl := &keptLevels{fakeLevels: fl}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return kl })
	kl.setKept(cantCopy(app))
	_, _, err := app.updateHeld(context.Background(), heldBy{}, "acme/app", func(st *settings.Settings) { st.Label = "go" })
	var he *heldSaveError
	if !errors.As(err, &he) || he.code != http.StatusConflict || !he.final || !strings.Contains(he.msg, "can't be changed yet") || !strings.Contains(he.msg, "in the server's settings") {
		t.Fatalf("held save = %v, want read-only with the next step", err)
	}
	if st, ok := app.Settings.Get("acme/app"); ok && st.Label == "go" || len(fl.savesMade()) != 0 {
		t.Fatal("saved while it can't be copied")
	}
	// A setting levels don't hold is saved as usual.
	if _, after, err := app.updateHeld(context.Background(), heldBy{}, "acme/app", func(st *settings.Settings) { st.PlannerDaily = 7 }); err != nil || after.PlannerDaily != 7 {
		t.Fatalf("other save = %+v, %v; want it saved", after.PlannerDaily, err)
	}
}

// A repository in no project whose values are saved from the Settings page
// (or by Mergepace itself) notes its owner on its rows (heldSave), so an
// organization's lock preview lists it among the levels below (#3010).
func TestHeldSaveNotesTheRepositorysOwner(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Config: config.Default()}
	ls := app.keptChainsOf(db) // as levelsStore gives it
	org := levels.Ref{Kind: levels.Org, ID: store.OrgKey("github.com", "50"), Name: "acme"}
	for _, c := range []struct {
		repo store.Repository
		by   heldBy
	}{
		{store.Repository{Host: "github.com", OwnerID: "50", RepoID: "71", OwnerLogin: "acme", Name: "acme/person"}, heldBy{login: "octo", id: 7}},
		{store.Repository{Host: "github.com", OwnerID: "50", RepoID: "72", OwnerLogin: "acme", Name: "acme/server"}, asServer},
	} {
		ref := levels.Ref{Kind: levels.Repo, ID: store.RepoKey(c.repo.Host, c.repo.RepoID), Name: c.repo.Name}
		change := store.Change{Setting: levels.Mode, Op: store.SetValue, Value: settings.ModeWatch, Summary: "Mode: changed for this repository."}
		if _, err := heldSave(ctx, ls, c.repo, ref, c.by, []store.Change{change}); err != nil {
			t.Fatalf("%s: %v", c.repo.Name, err)
		}
	}
	b, err := db.LevelsBelow(ctx, org, levels.Mode)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range b.Values {
		got = append(got, v.Level.Name)
	}
	if fmt.Sprint(got) != "[acme/person acme/server]" {
		t.Errorf("below the organization: %q, want both repositories", got)
	}
}

// safetyRowDisabled: the Merge safety row with this id has controls, and
// every one is read-only (#4181: rows, no fieldsets).
func safetyRowDisabled(body, id string) bool {
	i := strings.Index(body, `<li class="ui-row ui-row-wrap" id="`+id+`"`)
	if i < 0 {
		return false
	}
	controls := regexp.MustCompile(`<(?:input|select)\b[^>]*>`).FindAllString(body[i:i+strings.Index(body[i:], "</li>")], -1)
	n := 0
	for _, c := range controls {
		if strings.Contains(c, `type="hidden"`) {
			continue
		}
		n++
		if !strings.Contains(c, " disabled") {
			return false
		}
	}
	return n > 0
}
