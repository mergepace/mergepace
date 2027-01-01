package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// Skills the worker puts in place (docs/design/projects, "Skills:
// references agents follow", "Putting skills in place"): before the agent
// starts, the role's skills are written, at their pins, into the checkout's
// skills folder, kept out of git, and removed when the run ends.

// startSkill is one skill of start_info's answer: its text is read with
// get_reference by its id.
type startSkill struct {
	Name string `json:"name"`
	ID   int64  `json:"id"`
}

type skillsKey struct{}

type skillsOnlyKey struct{}

// withSkillsOnly carries a start's skills_only setting to the run.
func withSkillsOnly(ctx context.Context, on bool) context.Context {
	if !on {
		return ctx
	}
	return context.WithValue(ctx, skillsOnlyKey{}, true)
}

// cantLimitSkillsLine is the start line for an agent tool that can't be
// started with only the skills in force.
const cantLimitSkillsLine = "This agent tool can't limit skills: it may also use skills Mergepace didn't put there; the run goes on.\n"

// argvSkills is argv, with the adapter's arguments that limit the run to
// the checkout's skills added when skills_only is on for the start. line
// is what to say on the start line when it is on and the agent tool can't
// limit skills (an adapter that doesn't say it can, or any command). A
// recovery start has no skills and is never limited.
func (w *workCmd) argvSkills(ctx context.Context, role, tier, prompt string) (argv []string, stdin, line string) {
	on, _ := ctx.Value(skillsOnlyKey{}).(bool)
	if !on || role == recoveryRole {
		argv, stdin = w.argv(tier, prompt)
		return argv, stdin, ""
	}
	a := w.adapter()
	limit, ok := agentpkg.SkillsOnlyArgs(a)
	if !ok {
		argv, stdin = w.argv(tier, prompt)
		return argv, stdin, cantLimitSkillsLine
	}
	return a.Command(append(agentpkg.ForHelp(a, w.help, splitArgs(w.tierArgs(tier))), limit...), prompt), "", ""
}

// withSkills carries a start's skills to the run.
func withSkills(ctx context.Context, skills []startSkill) context.Context {
	if len(skills) == 0 {
		return ctx
	}
	return context.WithValue(ctx, skillsKey{}, skills)
}

const (
	skillsManifest = "mergepace-skills" // in .git: what the worker wrote, for a leftover after a crash
	skillMaxFiles  = 50
	skillMaxBytes  = 2 << 20
)

var skillNameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// skillFilePath is whether p is a plain relative path inside a skill
// folder: no "..", no absolute or drive path, no backslash.
func skillFilePath(p string) bool {
	return p != "" && len(p) <= 300 && !strings.ContainsAny(p, "\\\x00:") &&
		path.Clean(p) == p && !path.IsAbs(p) && p != "." && !strings.HasPrefix(p, "../")
}

// referenceDoc is the part of get_reference's answer the worker reads.
type referenceDoc struct {
	// Pin is the version served: what is reported as put in place.
	Pin  string   `json:"pin"`
	Doc  string   `json:"doc"`
	Docs []string `json:"docs"`
	Text string   `json:"text"`
}

// getReferenceDoc reads one document of a reference, at its pin.
func (w *workCmd) getReferenceDoc(ctx context.Context, repo, token string, id int64, doc string) (referenceDoc, error) {
	var a referenceDoc
	q := url.Values{"repo": {repo}}
	if doc != "" {
		q.Set("doc", doc)
	}
	u := strings.TrimRight(w.key.Server, "/") + "/api/v1/references/" + strconv.FormatInt(id, 10) + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return a, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := w.client.Do(req)
	if err != nil {
		return a, fmt.Errorf("Mergepace didn't answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return a, fmt.Errorf("Mergepace answered %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, skillMaxBytes+(64<<10))).Decode(&a); err != nil {
		return a, fmt.Errorf("the answer couldn't be read")
	}
	return a, nil
}

// putSkills writes the skills into dir's skills folder and returns what
// takes them away again (call it when the run ends). A skill that can't be
// fetched is said on out and left out; the run goes on. A skill folder
// that is already in the repository is never touched.
func (w *workCmd) putSkills(ctx context.Context, dir, repo, token string, skills []startSkill, out io.Writer) (remove func()) {
	folder := agentpkg.SkillsFolder(w.adapter())
	removeSkills(dir, folder) // leftovers of a run that crashed
	remove = func() { removeSkills(dir, folder) }
	if len(skills) == 0 {
		return remove
	}
	root := filepath.Join(dir, filepath.FromSlash(folder))
	var written []string
	ew, _ := ctx.Value(endWordsKey{}).(*endWords)
	put := &endWords{} // this put's skills, reported now
	defer func() { w.reportSkillsInPlace(ctx, token, put.inPlace) }()
	for _, sk := range skills {
		if !skillNameRE.MatchString(sk.Name) || len(sk.Name) > 64 || sk.ID <= 0 {
			continue
		}
		target := filepath.Join(root, sk.Name)
		if _, err := os.Lstat(target); err == nil {
			pin, same := w.sameAsRepoCopy(ctx, target, repo, token, sk)
			if same {
				fmt.Fprintf(out, "Skill %s: using the repository's copy (its text is the same)\n", sk.Name)
				ew.addInPlace(sk.ID, pin)
				put.addInPlace(sk.ID, pin)
			} else {
				fmt.Fprintf(out, "Skill %s: using the repository's copy; its text differs, so it isn't counted as received\n", sk.Name)
			}
			continue
		}
		pin, err := w.writeSkill(ctx, target, repo, token, sk)
		if err != nil {
			os.RemoveAll(target)
			fmt.Fprintf(out, "Skill %s: couldn't be fetched (%v); the run goes on without it, and it isn't counted as received\n", sk.Name, err)
			continue
		}
		ew.addInPlace(sk.ID, pin)
		put.addInPlace(sk.ID, pin)
		written = append(written, sk.Name)
	}
	if len(written) > 0 {
		keepOutOfGit(dir, folder, written)
	}
	return remove
}

// reportSkillsTimeout is the longest the start of a run waits for its
// report of the skills put in place.
const reportSkillsTimeout = 15 * time.Second

// reportSkillsInPlace tells Mergepace, with start key token, which skills
// were put in place, before the agent starts (#1365), so can_merge sees
// them while it works. A report that fails (a server older than the route
// answers 404 or 403) is left: the run goes on, and the end reports them
// again (endWords.body), which counts the same.
func (w *workCmd) reportSkillsInPlace(ctx context.Context, token string, skills []inPlaceSkill) {
	if len(skills) == 0 || token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportSkillsTimeout)
	defer cancel()
	_, _ = w.call(ctx, "/api/v1/work/skills", token, map[string]any{"skills_in_place": skills}, nil)
}

// writeSkill reads a skill's SKILL.md and its other files and writes them
// into target. Only text, at most 50 files and 2 MB, only paths inside it.
// It returns the version served, which is what is reported as put in place.
func (w *workCmd) writeSkill(ctx context.Context, target, repo, token string, sk startSkill) (string, error) {
	pin, err := w.writeSkillFiles(ctx, target, repo, token, sk)
	if err == nil && pin == "" {
		err = fmt.Errorf("its version isn't known")
	}
	return pin, err
}

// sameAsRepoCopy is whether the repository's own copy of a skill (its
// SKILL.md) has exactly the text Mergepace serves; only then does it count
// as received. pin is the version served. A copy that can't be compared
// doesn't count (fails closed).
func (w *workCmd) sameAsRepoCopy(ctx context.Context, target, repo, token string, sk startSkill) (pin string, same bool) {
	first, err := w.getReferenceDoc(ctx, repo, token, sk.ID, "")
	if err != nil || first.Pin == "" || first.Text == "" {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(target, "SKILL.md"))
	if err != nil || first.Doc != "SKILL.md" && !slices.Contains(first.Docs, "SKILL.md") {
		return "", false
	}
	if first.Doc != "SKILL.md" { // a folder's first document isn't its SKILL.md
		d, err := w.getReferenceDoc(ctx, repo, token, sk.ID, "SKILL.md")
		if err != nil || d.Text == "" {
			return "", false
		}
		first.Text = d.Text
	}
	return first.Pin, string(b) == first.Text
}

func (w *workCmd) writeSkillFiles(ctx context.Context, target, repo, token string, sk startSkill) (string, error) {
	first, err := w.getReferenceDoc(ctx, repo, token, sk.ID, "")
	if err != nil {
		return "", err
	}
	files := first.Docs
	if first.Doc != "" && !slices.Contains(files, first.Doc) {
		files = append([]string{first.Doc}, files...)
	}
	if len(files) == 0 || len(files) > skillMaxFiles || !slices.Contains(files, "SKILL.md") {
		return "", fmt.Errorf("it has no SKILL.md or too many files")
	}
	total := 0
	for _, f := range files {
		if !skillFilePath(f) {
			return "", fmt.Errorf("a file name isn't a plain path")
		}
		text := first.Text
		if f != first.Doc {
			d, err := w.getReferenceDoc(ctx, repo, token, sk.ID, f)
			if err != nil {
				return "", err
			}
			text = d.Text
		}
		if total += len(text); total > skillMaxBytes {
			return "", fmt.Errorf("it is over 2 MB")
		}
		p := filepath.Join(target, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", err
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(text, "#!") {
			mode = 0o700 // scripts stay runnable
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			return "", err
		}
	}
	return first.Pin, nil
}

// keepOutOfGit lists the written skills in .git/info/exclude and in the
// manifest removeSkills reads. No .git folder: nothing to keep out of.
func keepOutOfGit(dir, folder string, names []string) {
	gd := filepath.Join(dir, ".git")
	if st, err := os.Stat(gd); err != nil || !st.IsDir() {
		return
	}
	var ex, man strings.Builder
	for _, n := range names {
		ex.WriteString("/" + folder + "/" + n + "/\n")
		man.WriteString(n + "\n")
	}
	_ = os.MkdirAll(filepath.Join(gd, "info"), 0o755)
	if f, err := os.OpenFile(filepath.Join(gd, "info", "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(ex.String())
		f.Close()
	}
	_ = os.WriteFile(filepath.Join(gd, skillsManifest), []byte(man.String()), 0o600)
}

// removeSkills deletes the skill folders the manifest lists (only those:
// never a folder of the repository's own), their exclude lines, the
// manifest and a skills folder it leaves empty.
func removeSkills(dir, folder string) {
	gd := filepath.Join(dir, ".git")
	b, err := os.ReadFile(filepath.Join(gd, skillsManifest))
	if err != nil {
		return
	}
	root := filepath.Join(dir, filepath.FromSlash(folder))
	drop := map[string]bool{}
	for _, n := range strings.Fields(string(b)) {
		if skillNameRE.MatchString(n) {
			os.RemoveAll(filepath.Join(root, n))
			drop["/"+folder+"/"+n+"/"] = true
		}
	}
	if eb, err := os.ReadFile(filepath.Join(gd, "info", "exclude")); err == nil {
		var keep []string
		for _, l := range strings.Split(string(eb), "\n") {
			if l != "" && !drop[l] {
				keep = append(keep, l)
			}
		}
		text := strings.Join(keep, "\n")
		if text != "" {
			text += "\n"
		}
		_ = os.WriteFile(filepath.Join(gd, "info", "exclude"), []byte(text), 0o644)
	}
	_ = os.Remove(filepath.Join(gd, skillsManifest))
	_ = os.Remove(root) // only when empty
	if i := strings.LastIndex(folder, "/"); i > 0 {
		_ = os.Remove(filepath.Join(dir, filepath.FromSlash(folder[:i])))
	}
}
