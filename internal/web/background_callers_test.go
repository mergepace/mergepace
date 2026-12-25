package web

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
)

// background names the loop and runs its calls at Background priority.
func TestBackgroundNamesTheLoop(t *testing.T) {
	t.Parallel()
	ctx := background(context.Background(), "status issue")
	if c, p := integration.CallerOf(ctx), integration.PriorityOf(ctx); c != "status issue" || p != integration.Background {
		t.Fatalf("got %q at priority %v, want \"status issue\" at Background", c, p)
	}
}

// Every loop `serve` starts that reads the git host names itself and runs
// at Background priority, or Report > GitHub calls shows its calls as
// "other" and they compete with pages when the budget runs low (#3502).
// Each function below must set that up before it reads anything. The
// merge checks a loop queues keep "merge check" and Urgent (they build
// their own context).
func TestBackgroundLoopsNameThemselves(t *testing.T) {
	t.Parallel()
	loops := []struct {
		file, fn, want string
	}{
		{"check_loop.go", "runSweepJob", `background(ctx, "merge check sweep")`},
		{"check_stale.go", "RecheckStale", `background(ctx, "settings recheck")`},
		{"statusissue.go", "KeepStatusIssues", `background(ctx, "status issue")`},
		{"deploy.go", "KeepDeployFacts", `background(ctx, "deploy facts")`},
		{"digest.go", "KeepDigests", `integration.WithPriority(integration.WithCaller(ctx, "digest"), integration.Background)`},
		{"../../cmd/mergepace/wire.go", "buildServer", `integration.WithPriority(integration.WithCaller(ctx, "key sweep"), integration.Background)`},
		{"../../cmd/mergepace/wire.go", "buildServer", `integration.WithPriority(integration.WithCaller(ctx, "setup checks"), integration.Background)`},
	}
	for _, l := range loops {
		src, err := os.ReadFile(l.file)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, l.file, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name != l.fn || fd.Body == nil {
				continue
			}
			found = true
			body := string(src[fset.Position(fd.Body.Pos()).Offset:fset.Position(fd.Body.End()).Offset])
			if !strings.Contains(body, l.want) {
				t.Errorf("%s in %s doesn't run its git host calls as %s", l.fn, l.file, l.want)
			}
		}
		if !found {
			t.Errorf("%s not found in %s: update this test", l.fn, l.file)
		}
	}
}
