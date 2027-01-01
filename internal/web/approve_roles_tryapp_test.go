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

// A Try the app run can't approve, even with its kind saved as needed and
// whatever case its start's kind was saved in (#1726); the refusal says
// what to do next. The Database kind's run, needed, still approves.
func TestTryAppCantApprove(t *testing.T) {
	t.Parallel()
	for _, startKind := range []string{reviewkinds.TryItName, " try the APP "} {
		app := tryAppStartApp(t, startKind)
		ctx := context.Background()
		want := KindCantApprove(reviewkinds.TryItName, "s-00000000f1")
		if why, err := app.roleRefusal(ctx, "acme/app", "tryit-a-s-00000000f1", "", "", useApprove); err != nil || why != want {
			t.Fatalf("kind %q: Try the app's approval: %q %v", startKind, why, err)
		}
		if why, err := app.roleRefusal(ctx, "acme/app", "tryit-a", "s-00000000f1", "", useApprove); err != nil || why != want {
			t.Fatalf("kind %q: Try the app's start key: %q %v", startKind, why, err)
		}
		if err := app.mcpRoleCheck(ctx, "acme/app", "tryit-a-s-00000000f1", useApprove); err == nil || userErr(err) != want {
			t.Fatalf("kind %q: connector: %v", startKind, err)
		}
		if !strings.Contains(want, "Send your findings with request_changes") {
			t.Fatalf("the refusal doesn't say what to do: %q", want)
		}
		if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err != nil || why != "" {
			t.Fatalf("needed Database kind's approval: %q %v", why, err)
		}
		if why, err := app.roleRefusal(ctx, "acme/app", "reviewer-a-s-00000000a1", "", "", useApprove); err != nil || why != "" {
			t.Fatalf("general reviewer refused: %q %v", why, err)
		}
	}
}

// While the kinds in force can't be read, a Try the app run is still
// refused (fail closed), and so is another kind's (errStartUnread).
func TestTryAppCantApproveKindsUnread(t *testing.T) {
	t.Parallel()
	app := tryAppStartApp(t, reviewkinds.TryItName)
	app.LevelsOn = func(context.Context) bool { return true }
	app.LevelsDB = func() LevelsStore { return nil }
	ctx := context.Background()
	if why, err := app.roleRefusal(ctx, "acme/app", "tryit-a-s-00000000f1", "", "", useApprove); err != nil || why != KindCantApprove(reviewkinds.TryItName, "s-00000000f1") {
		t.Fatalf("Try the app with kinds unread: %q %v", why, err)
	}
	if why, err := app.roleRefusal(ctx, "acme/app", "kind-reviewer-a-s-00000000e1", "", "", useApprove); err == nil && why == "" {
		t.Fatal("Database kind approved while the kinds can't be read")
	}
}
