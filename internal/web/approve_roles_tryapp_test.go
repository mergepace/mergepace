package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// tryAppStartApp is kindStartApp's server with s-00000000f1, a reviewer
// start made for the kind called startKind, and Try the app saved for
// acme/app as needed (not advice only) beside Database.
func tryAppStartApp(t *testing.T, startKind string) *Server {
	t.Helper()
	app, kdb := kindStartApp(t)
	kdb.mu.Lock()
	kdb.starts = append(kdb.starts, launcher.Start{ID: "s-00000000f1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review_kind", Kind: startKind,
		PR: 42, Head: "abc123", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	kdb.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = append(st.Kinds, reviewkinds.Kind{Name: "try the app", Files: []string{reviewkinds.EveryPull}, Text: "Use it.", Size: reviewkinds.SizeStandard})
	}); err != nil {
		t.Fatal(err)
	}
	return app
}

// A Try the app run approves as every kind does once it is needed
// (#1524), whatever case its start's kind was saved in; advice only, it is
// refused as every advice only kind is, with what to do next. The Database
// kind's run, needed, still approves.
func TestTryAppApprovesWhenNeeded(t *testing.T) {
	t.Parallel()
	for _, startKind := range []string{reviewkinds.TryItName, " try the APP "} {
		app := tryAppStartApp(t, startKind)
		ctx := context.Background()
		if why, err := app.roleRefusal(ctx, "acme/app", "tryit-a-s-00000000f1", "", "", useApprove); err != nil || why != "" {
			t.Fatalf("kind %q: needed Try the app's approval: %q %v", startKind, why, err)
		}
		if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err != nil || why != "" {
			t.Fatalf("needed Database kind's approval: %q %v", why, err)
		}
		if why, err := app.roleRefusal(ctx, "acme/app", "reviewer-a-s-00000000a1", "", "", useApprove); err != nil || why != "" {
			t.Fatalf("general reviewer refused: %q %v", why, err)
		}
	}
	app := tryAppStartApp(t, reviewkinds.TryItName)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		for i := range st.Kinds {
			if reviewkinds.IsTryIt(st.Kinds[i].Name) {
				st.Kinds[i].Advice = true
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	want := KindCantApprove("try the app", "s-00000000f1") // its saved name
	if why, err := app.roleRefusal(context.Background(), "acme/app", "tryit-a-s-00000000f1", "", "", useApprove); err != nil || why != want {
		t.Fatalf("advice only Try the app's approval: %q %v", why, err)
	}
	if !strings.Contains(want, "Send your findings with request_changes") {
		t.Fatalf("the refusal doesn't say what to do: %q", want)
	}
}

// While the kinds in force can't be read, a Try the app run is refused
// (fail closed: errStartUnread), as another kind's is.
func TestTryAppCantApproveKindsUnread(t *testing.T) {
	t.Parallel()
	app := tryAppStartApp(t, reviewkinds.TryItName)
	app.LevelsOn = func(context.Context) bool { return true }
	app.LevelsDB = func() LevelsStore { return nil }
	ctx := context.Background()
	if why, err := app.roleRefusal(ctx, "acme/app", "tryit-a-s-00000000f1", "", "", useApprove); err == nil && why == "" {
		t.Fatal("Try the app approved while the kinds can't be read")
	}
	if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err == nil && why == "" {
		t.Fatal("Database kind approved while the kinds can't be read")
	}
}
