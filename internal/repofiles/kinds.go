package repofiles

import "strings"

// Default returns the registry of the kinds in the design's order. Each call
// returns its own copy, so a caller can Register more.
func Default() *Registry {
	r := &Registry{}
	for _, k := range []Kind{
		{Name: "agents", File: "AGENTS.md", Names: []string{"AGENTS.md"}, Tell: tellAgents},
		{Name: "contributing", File: "CONTRIBUTING.md", Names: []string{"CONTRIBUTING*"}},
		{Name: "pr_template", File: "pull_request_template.md", Names: []string{"pull_request_template*", "pull_request_template/"}},
		{Name: "issue_templates", File: "ISSUE_TEMPLATE/", Names: []string{"issue_template*", "issue_template/"}},
		{Name: "security", File: "SECURITY.md", Names: []string{"SECURITY*"}},
		{Name: "codeowners", File: "CODEOWNERS", Names: []string{"CODEOWNERS"}},
		{Name: "gitignore_secrets", File: ".gitignore", RootOnly: true, Tell: tellGitignore},
		{Name: "readme", File: "README.md", Names: []string{"README*"}},
		{Name: "license", File: "LICENSE", Names: []string{"LICENSE*", "LICENCE*", "COPYING*"}},
		{Name: "editorconfig", File: ".editorconfig", Names: []string{".editorconfig"}, RootOnly: true},
		{Name: "ci_tests", Tell: tellCI},
		{Name: "skills", File: SharedSkillsFolder + "/README.md", DefaultOff: true, Tell: tellSkills},
	} {
		if err := r.Register(k); err != nil {
			panic(err) // the names above are fixed and distinct
		}
	}
	return r
}

// tellAgents: AGENTS.md present; or missing, with the vendor files found
// reported apart.
func tellAgents(k Kind, f Facts) Result {
	res := tellFiles(k, f)
	if res.Status == Present {
		return res
	}
	var vendor []string
	for _, v := range f.VendorFiles {
		dir, name := splitDir(v)
		for _, fo := range f.Folders {
			if !fo.Readable || !sameDir(fo.Path, dir) {
				continue
			}
			for _, e := range fo.Files {
				if strings.EqualFold(e, name) {
					vendor = append(vendor, v)
				}
			}
		}
	}
	if res.Status == Missing {
		res.VendorFiles = vendor
	}
	// Vendor files found don't make a list we couldn't read any more readable:
	// can't check stays can't check.
	return res
}

func splitDir(p string) (dir, name string) {
	trail := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		dir, name = p[:i], p[i+1:]
	} else {
		name = p
	}
	if trail {
		name += "/"
	}
	return dir, name
}

func sameDir(a, b string) bool {
	if isRoot(a) && isRoot(b) {
		return true
	}
	return strings.Trim(a, "/") == strings.Trim(b, "/")
}

// tellGitignore: present only when the lines cover .env* and private keys.
func tellGitignore(_ Kind, f Facts) Result {
	g := f.Gitignore
	switch {
	case !g.Readable:
		return Result{Status: CantCheck, Why: "the .gitignore couldn't be read"}
	case !g.Exists:
		return Result{Status: Missing, Why: "no .gitignore"}
	}
	set := map[string]bool{}
	for _, l := range g.Lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		neg := strings.HasPrefix(l, "!")
		l = strings.TrimPrefix(l, "!")
		l = strings.TrimPrefix(strings.TrimPrefix(l, "**/"), "/")
		if neg {
			delete(set, l)
		} else {
			set[l] = true
		}
	}
	var lacks []string
	if !(set[".env*"] || (set[".env"] && set[".env.*"])) {
		lacks = append(lacks, ".env*")
	}
	keys := false
	for _, p := range []string{"*.pem", "*.key", "*.p12", "id_rsa", "id_rsa*", "id_ed25519", "id_ed25519*"} {
		keys = keys || set[p]
	}
	if !keys {
		lacks = append(lacks, "private keys (*.pem, *.key)")
	}
	if len(lacks) > 0 {
		return Result{Status: Missing, Paths: []string{".gitignore"}, Why: "lines missing for " + strings.Join(lacks, " and ")}
	}
	return Result{Status: Present, Paths: []string{".gitignore"}}
}

// tellCI: a CI check ran on the default branch in the last 30 days.
func tellCI(_ Kind, f Facts) Result {
	switch f.CIRan {
	case Yes:
		return Result{Status: Present}
	case No:
		return Result{Status: Missing}
	}
	return Result{Status: CantCheck, Why: "no record of CI runs"}
}

// tellSkills: present when the shared skills folder holds at least one folder
// with a SKILL.md. Without it, the vendor folders that do are named apart. A
// skill in force whose folder is in this repository but isn't there is named
// in Why ("Can't find <skill> in <repo>"), whatever the status.
func tellSkills(_ Kind, f Facts) Result {
	var res Result
	var shared *SkillDir
	var vendor []string
	for i, d := range f.SkillDirs {
		switch {
		case sameDir(d.Path, SharedSkillsFolder):
			shared = &f.SkillDirs[i]
		case d.Readable && len(d.Skills) > 0:
			vendor = append(vendor, strings.Trim(d.Path, "/")+"/")
		}
	}
	switch {
	case shared == nil || !shared.Readable:
		res = Result{Status: CantCheck, Why: "the " + SharedSkillsFolder + " folder couldn't be read"}
	case len(shared.Skills) > 0:
		res.Status = Present
		for _, n := range shared.Skills {
			res.Paths = append(res.Paths, joinPath(shared.Path, n)+"/SKILL.md")
		}
	default:
		res.Status = Missing
		res.VendorFiles = vendor
		if len(vendor) > 0 {
			res.Why = "Skills only in " + strings.Join(vendor, ", ") + ": other agent tools won't see them."
		}
	}
	var lost []string
	for _, s := range f.SkillsInForce {
		switch inSkillDirs(f.SkillDirs, s.Dir) {
		case No:
			lost = append(lost, "Can't find "+s.Name+" in "+f.Repo+".")
		case Unknown:
			// Its folder couldn't be read: nothing to say, never a guess.
		}
	}
	if len(lost) > 0 {
		if res.Why != "" {
			res.Why += " "
		}
		res.Why += strings.Join(lost, " ")
	}
	return res
}

// inSkillDirs: is the skill folder dir (parent/name) listed in the skills
// folder parent? Unknown when that folder isn't among the dirs or couldn't be
// read.
func inSkillDirs(dirs []SkillDir, dir string) Tri {
	parent, name := splitDir(strings.Trim(dir, "/"))
	for _, d := range dirs {
		if !sameDir(d.Path, parent) {
			continue
		}
		if !d.Readable {
			return Unknown
		}
		for _, n := range d.Skills {
			if n == name {
				return Yes
			}
		}
		return No
	}
	return Unknown
}
