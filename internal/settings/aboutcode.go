package settings

import "github.com/mergepace/mergepace/internal/config"

// AboutCodeLooser says what gets looser when prompts.about_code goes from
// off to on (docs/design/prompts/README.md, part 2): builders and
// reviewers are then sent facts about the repository's code again. Turning
// it off is never looser. was and now are read as config.CleanAboutCode
// reads them. Nil when nothing gets looser.
func AboutCodeLooser(was, now string) []string {
	if config.CleanAboutCode(was) == config.AboutCodeOff && config.CleanAboutCode(now) == config.AboutCodeOn {
		return []string{"Looser: builders and reviewers are told about this repository's code again: its languages, its main folders, where tests go and where reviews asked for changes."}
	}
	return nil
}
