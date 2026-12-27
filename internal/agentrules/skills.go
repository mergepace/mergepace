package agentrules

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/plaintext"
	"github.com/mergepace/mergepace/internal/wording"
)

// Skills (docs/design/projects/README.md, "Skills: references agents
// follow"): a skill is a reference marked Kind KindSkill. It points to a
// folder in a repository in the open Agent Skills format (a SKILL.md at its
// top, maybe other files) that teaches an agent one kind of work. Its
// name, when and roles are typed by the person adding it, never read from
// the source. Skills count in the level's MaxReferences and its
// MaxReferenceBytes like any reference.

// KindSkill is the Kind of a reference that is a skill.
const KindSkill = "skill"

// Limits for skills.
const (
	// MaxSkillNameChars is the most characters in a skill's name.
	MaxSkillNameChars = 64
	// MaxSkillWhenChars is the most characters in a skill's when.
	MaxSkillWhenChars = 200
	// SkillFile is the file every skill folder has at its top.
	SkillFile = sources.SkillFileName
)

// skillName is a skill's name as the format asks: lowercase letters,
// digits and hyphens.
var skillName = regexp.MustCompile(`^[a-z0-9-]+$`)

// IsSkill is whether the reference is a skill.
func (r Reference) IsSkill() bool { return r.Kind == KindSkill }

// ForRole is whether the skill is for a start of role (RoleMatches, as
// rules blocks): it names no role, or names this one; a reviewer of one
// kind (reviewer/database) also gets the skills naming reviewer.
func (r Reference) ForRole(role string) bool { return RoleMatches(r.Roles, role) }

// ForRoles is ForRole for a start that reads as any of held: a builder on a
// task of one kind reads as builder and builder/<kind> (BuilderRoles).
func (r Reference) ForRoles(held ...string) bool { return RolesMatch(r.Roles, held...) }

// checkSkill says what's wrong with the skill fields of one cleaned
// reference (name names it in the message, where its level), or nil. A
// document may set none of them; a skill needs a git folder (a skill is a
// folder, so web pages are refused), a name, a one-line when and known
// roles. Whether the folder has SKILL.md at its top is checked when it's
// read (the check here makes no call).
func checkSkill(name, where string, r Reference) error {
	switch r.Kind {
	case "":
		if r.Name != "" || r.When != "" || len(r.Roles) > 0 {
			return fmt.Errorf("%s at %s has a name, when or roles, which only skills have. Add kind: skill, or leave them out.", name, where)
		}
		return nil
	case KindSkill:
	default:
		return fmt.Errorf("%s at %s names the kind %q. Use kind: skill for a skill, or leave kind out for a document.", name, where, clip(r.Kind))
	}
	switch {
	case r.Source != "git":
		return fmt.Errorf("%s at %s is a skill, so it must be a folder in a repository (git), not %s: a skill is a folder.", name, where, clip(r.Source))
	case strings.EqualFold(path.Base(strings.SplitN(r.Address, "@", 2)[0]), SkillFile):
		return fmt.Errorf("%s at %s points to the skill's %s. Point to the folder it is in instead.", name, where, SkillFile)
	case r.Name == "":
		return fmt.Errorf("%s at %s is a skill with no name. Give it its folder's name, like systematic-debugging.", name, where)
	case utf8.RuneCountInString(r.Name) > MaxSkillNameChars || !skillName.MatchString(r.Name):
		return fmt.Errorf("%s at %s has the skill name %q. Use lowercase letters, digits and hyphens only, at most %d characters, like systematic-debugging.", name, where, clip(r.Name), MaxSkillNameChars)
	case r.When == "":
		return fmt.Errorf("%s at %s is a skill with no when. Say in one line when agents should use it, like Before fixing any bug or failing test.", name, where)
	case !plaintext.Label(r.When):
		return fmt.Errorf("%s at %s has an invisible character or a line break in its when. Type it again on one line.", name, where)
	case utf8.RuneCountInString(r.When) > MaxSkillWhenChars:
		return fmt.Errorf("%s at %s has a when of %s characters; the most is %d. Shorten it.", name, where, wording.Thousands(utf8.RuneCountInString(r.When)), MaxSkillWhenChars)
	case unknownRole(r.Roles) != "":
		return fmt.Errorf("%s at %s names the role %q, which isn't one of %s. Use those names, or leave roles out for every role.", name, where, clip(unknownRole(r.Roles)), RolesList())
	}
	return nil
}

// HasScripts are the files of a skill folder (paths inside the folder)
// that aren't its SKILL.md or Markdown: the code an admin sees before it
// reaches an agent ("Has scripts: scripts/check.sh, …"). Sorted; nil when
// the folder holds only SKILL.md and Markdown.
func HasScripts(files []string) []string {
	var out []string
	for _, f := range files {
		if f == SkillFile || strings.EqualFold(path.Ext(f), ".md") {
			continue
		}
		out = append(out, f)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// LevelSkill is a skill listed at one level: Where names that level as a
// message says it ("organization fabrikam", "this server"), and NotSent,
// set by SkillsInForce, says why it isn't sent ("" when it is).
type LevelSkill struct {
	Reference
	Where   string
	NotSent string
}

// SkillsInForce are the skills of a repository's levels, given highest
// level first (server, organization, project, repository): references that
// aren't skills are left out. Names are unique among the skills in force,
// so on a clash the higher level's is kept and each lower one is marked
// "Same name as <where>'s skill; not sent". The order is kept.
func SkillsInForce(skills []LevelSkill) []LevelSkill {
	var out []LevelSkill
	first := map[string]string{}
	for _, s := range skills {
		if !s.IsSkill() {
			continue
		}
		s.NotSent = ""
		if where, clash := first[s.Name]; clash {
			s.NotSent = "Same name as " + where + "'s skill; not sent"
		} else {
			first[s.Name] = s.Where
		}
		out = append(out, s)
	}
	return out
}
