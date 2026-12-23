package settings

import "github.com/mergepace/mergepace/internal/config"

// SkillsOnlyLooser says what gets looser when skills_only goes from on to
// off: the agent may then use skills Mergepace didn't put there, such as
// the ones in the person's own account. Turning it on is never looser. Nil
// when nothing gets looser.
func SkillsOnlyLooser(was, now config.Config) []string {
	if was.SkillsOnly && !now.SkillsOnly {
		return []string{"Looser: agents may use skills that aren't in this repository's list, such as the ones in the account they run as."}
	}
	return nil
}
