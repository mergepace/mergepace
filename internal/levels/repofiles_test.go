package levels

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func rf(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func repoFilesOf(t *testing.T, c Chain, srv Level) Resolved {
	t.Helper()
	return resolveOK(t, c, srv).Get(RepoFiles)
}

func TestRepoFilesServerDefault(t *testing.T) {
	t.Parallel()
	srv := serverLevel(config.Default())
	got, _ := srv.Settings[RepoFiles].Value.(map[string]string)
	if len(got) < 10 {
		t.Fatalf("server default %v, want every kind", got)
	}
	for k, v := range got {
		want := config.RepoFileRecommended
		if k == "skills" {
			want = config.RepoFileOff // most repositories need no skills
		}
		if v != want {
			t.Errorf("%s is %q by default, want %s", k, v, want)
		}
	}
	if err := srv.Validate(); err != nil {
		t.Fatal(err)
	}
	// A server file value is read.
	c := config.Default()
	c.RepoFiles = rf("agents", "required", "license", "off")
	got, _ = serverLevel(c).Settings[RepoFiles].Value.(map[string]string)
	if got["agents"] != "required" || got["license"] != "off" || got["readme"] != "recommended" {
		t.Errorf("from the server's file: %v", got)
	}
}

func TestRepoFilesNearestWinsPerKind(t *testing.T) {
	t.Parallel()
	srv := server()
	c := Chain{
		Org:  level(orgRef, one(RepoFiles, set(rf("agents", "required", "readme", "off")))),
		Repo: level(repoRef, one(RepoFiles, set(rf("readme", "recommended")))),
	}
	got := repoFilesOf(t, c, srv)
	want := rf("agents", "required", "readme", "recommended")
	if !got.Set || !reflect.DeepEqual(got.Value, want) || got.From != repoRef {
		t.Errorf("got %+v, want %v from the repository", got, want)
	}
}

func TestRepoFilesLocks(t *testing.T) {
	t.Parallel()
	srv := server()
	// locked: nothing below changes it, and what is below is kept.
	c := Chain{
		Org:  level(orgRef, one(RepoFiles, setLock(rf("agents", "required"), Locked))),
		Repo: level(repoRef, one(RepoFiles, set(rf("agents", "off", "readme", "required")))),
	}
	got := repoFilesOf(t, c, srv)
	if got.LockedBy == nil || *got.LockedBy != orgRef || got.Value.(map[string]string)["agents"] != "required" || got.Value.(map[string]string)["readme"] != "recommended" || len(got.Kept) != 1 {
		t.Errorf("locked: %+v", got)
	}
	// stricter: a lower level may tighten a kind, never loosen one.
	c = Chain{
		Org:  level(orgRef, one(RepoFiles, setLock(rf("agents", "required", "readme", "recommended"), Stricter))),
		Repo: level(repoRef, one(RepoFiles, set(rf("agents", "off", "readme", "required", "license", "off")))),
	}
	got = repoFilesOf(t, c, srv)
	want := rf("agents", "required", "readme", "required", "license", "off")
	if !reflect.DeepEqual(got.Value, want) || len(got.Floors) != 1 {
		t.Errorf("stricter: %+v, want %v", got, want)
	}
	// stricter with no value of its own floors with the value from above.
	c = Chain{
		Org:     level(orgRef, one(RepoFiles, set(rf("security", "required")))),
		Project: level(projectRef, one(RepoFiles, Entry{Lock: Stricter})),
		Repo:    level(repoRef, one(RepoFiles, set(rf("security", "off")))),
	}
	if got := repoFilesOf(t, c, srv); got.Value.(map[string]string)["security"] != "required" {
		t.Errorf("floor from above: %+v", got)
	}
}

func TestRepoFilesLooserLines(t *testing.T) {
	t.Parallel()
	srv := server()
	type preview struct {
		Lines  []string
		Looser bool
	}
	move := func(before, after map[string]string) preview {
		lines, err := SettingLooser(RepoFiles,
			Chain{Org: level(orgRef, one(RepoFiles, set(before))), Repo: level(repoRef, nil)},
			Chain{Org: level(orgRef, one(RepoFiles, set(after))), Repo: level(repoRef, nil)}, srv)
		if err != nil {
			t.Fatal(err)
		}
		return preview{Lines: lines, Looser: len(lines) > 0}
	}
	// Every step back in the order is looser.
	for _, c := range []struct{ from, to string }{
		{"required", "recommended"}, {"recommended", "off"}, {"required", "off"},
	} {
		p := move(rf("contributing", c.from), rf("contributing", c.to))
		want := "Looser: CONTRIBUTING.md was " + c.from + ", now " + c.to + "."
		if !p.Looser || len(p.Lines) == 0 || p.Lines[0] != want {
			t.Errorf("%s to %s: %v, want %q first", c.from, c.to, p.Lines, want)
		}
	}
	// Stricter moves give no Looser line.
	for _, c := range []struct{ from, to string }{
		{"off", "recommended"}, {"recommended", "required"}, {"off", "required"},
	} {
		p := move(rf("contributing", c.from), rf("contributing", c.to))
		if p.Looser {
			t.Errorf("%s to %s: %v, want nothing looser", c.from, c.to, p.Lines)
		}
	}
	// A kind that goes from the default to off is looser too.
	p := move(rf(), rf("readme", "off"))
	if !p.Looser || p.Lines[0] != "Looser: README.md was recommended, now off." {
		t.Errorf("default to off: %v", p.Lines)
	}
}

func TestRepoFilesRefusedOnSave(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]map[string]string{
		"unknown kind":  rf("changelog", "required"),
		"unknown value": rf("agents", "maybe"),
		"empty value":   rf("agents", ""),
	} {
		l := level(orgRef, one(RepoFiles, set(v)))
		err := l.Validate()
		if err == nil || !strings.Contains(err.Error(), "repo_files") || !strings.Contains(err.Error(), "required, recommended or off") {
			t.Errorf("%s: %v, want a plain refusal", name, err)
		}
	}
	if err := level(orgRef, one(RepoFiles, set(rf("agents", "required")))).Validate(); err != nil {
		t.Errorf("a good value: %v", err)
	}
}

func TestRepoFilesStoredUnreadableCountsAsRequired(t *testing.T) {
	t.Parallel()
	srv := server()
	c := Chain{Org: level(orgRef, one(RepoFiles, set(rf("agents", "maybe", "changelog", "off", "readme", "Off")))),
		Repo: level(repoRef, nil)}
	got := repoFilesOf(t, c, srv).Value.(map[string]string)
	if got["agents"] != "required" || got["changelog"] != "required" || got["readme"] != "off" {
		t.Errorf("got %v, want unreadable ones required", got)
	}
	// A value of the wrong type is refused, never replaced by a looser one.
	c = Chain{Repo: level(repoRef, one(RepoFiles, set("required")))}
	if _, err := Resolve(c, srv); err == nil {
		t.Error("a value of the wrong type should be refused")
	}
}

// A kind that is off by default reads as off when no level sets it, so a
// change from off to recommended is a plain line and the reverse is looser.
func TestRepoFilesSkillsOffByDefault(t *testing.T) {
	t.Parallel()
	if got := repoFileValue(nil, "skills"); got != config.RepoFileOff {
		t.Errorf("skills unset = %q, want off", got)
	}
	if got := repoFileValue(nil, "readme"); got != config.RepoFileRecommended {
		t.Errorf("readme unset = %q, want recommended", got)
	}
}
