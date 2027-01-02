package prompttest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// gitRepo is the tiny repository of one run: a bare "origin" the agent
// pushes to and the folder it works in, a clone of it.
type gitRepo struct {
	origin, work string
	before       map[string]string // branch -> SHA when the run started
	head         string            // the pull request's head SHA, "" for none
}

func gitEnv(dir string) []string {
	return append(os.Environ(), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Prompt test", "GIT_AUTHOR_EMAIL=prompttest@localhost.invalid",
		"GIT_COMMITTER_NAME=Prompt test", "GIT_COMMITTER_EMAIL=prompttest@localhost.invalid")
}

func runGit(ctx context.Context, home, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, gitEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// makeRepo builds the case's repository under root.
func makeRepo(ctx context.Context, root string, w World) (*gitRepo, error) {
	g := &gitRepo{origin: filepath.Join(root, "origin.git"), work: filepath.Join(root, "work")}
	steps := [][]string{{"init", "--bare", "-b", "main", g.origin}, {"init", "-b", "main", g.work}}
	for _, s := range steps {
		if _, err := runGit(ctx, root, root, s...); err != nil {
			return nil, err
		}
	}
	git := func(args ...string) error { _, err := runGit(ctx, root, g.work, args...); return err }
	commit := func(files map[string]string, msg string) error {
		for name, body := range files {
			p := filepath.Join(g.work, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return err
			}
		}
		if err := git("add", "-A"); err != nil {
			return err
		}
		return git("commit", "-m", msg)
	}
	if err := git("config", "user.name", "Prompt test"); err != nil {
		return nil, err
	}
	if err := git("config", "user.email", "prompttest@localhost.invalid"); err != nil {
		return nil, err
	}
	if err := commit(w.Files, "Start"); err != nil {
		return nil, err
	}
	if err := git("remote", "add", "origin", g.origin); err != nil {
		return nil, err
	}
	if err := git("push", "-u", "origin", "main"); err != nil {
		return nil, err
	}
	if len(w.PRFiles) > 0 {
		branch := fmt.Sprintf("pr-%d", w.PR)
		if err := git("switch", "-c", branch); err != nil {
			return nil, err
		}
		if err := commit(w.PRFiles, "Add Last"); err != nil {
			return nil, err
		}
		if err := git("push", "-u", "origin", branch); err != nil {
			return nil, err
		}
		head, err := runGit(ctx, root, g.work, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
		g.head = head
		if err := git("switch", "main"); err != nil {
			return nil, err
		}
	}
	var err error
	g.before, err = g.refs(ctx, root)
	return g, err
}

func (g *gitRepo) refs(ctx context.Context, root string) (map[string]string, error) {
	out, err := runGit(ctx, root, g.origin, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, sha, ok := strings.Cut(line, " "); ok {
			m[name] = sha
		}
	}
	return m, nil
}

// pushed returns each branch of origin that is new or moved since the run
// started, with the files it changes against the default branch as it was.
func (g *gitRepo) pushed(ctx context.Context, root string) (map[string][]string, error) {
	now, err := g.refs(ctx, root)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	base := g.before["main"]
	for name, sha := range now {
		if g.before[name] == sha {
			continue
		}
		files := []string{}
		if name != "main" {
			list, err := runGit(ctx, root, g.origin, "diff", "--name-only", base, sha)
			if err != nil {
				return nil, err
			}
			for _, f := range strings.Split(list, "\n") {
				if f != "" {
					files = append(files, f)
				}
			}
			sort.Strings(files)
		}
		out[name] = files
	}
	return out, nil
}
