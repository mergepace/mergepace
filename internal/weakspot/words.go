package weakspot

import "strings"

// lines says, for each kind, what was seen and when it counts.
var lines = map[Kind]string{
	SetupStopped:  "Repositories reached the step before and not this one for 3 days.",
	SlowPage:      "The page took over 2 seconds to answer.",
	PromiseBroken: "Mergepace noticed it by itself and had to free the work.",
	SteppedIn:     "Each time, a person did what Mergepace should have done, or undid it.",
	NeverActs:     "It is on and had work on 7 days or more, and did nothing for 14 days.",
	Disagree:      "The two were compared for a day that was over.",
	WrongDefault:  "Half or more of the workspaces that changed it moved it the same way.",
	NeedlessHold:  "A person started merging again, and main stayed green for 7 days.",
	NoEffect:      "The saved value isn't the one the engine's settings hold.",
	WastedRun:     "The run did nothing, and still cost a start.",
	DoneTwice:     "Two agents' pull requests for one task were open at the same time.",
	BackAndForth:  "Reviews asked for changes 3 times or more on one pull request.",
	WorseRelease:  "It happened at least 3 times more than on the same weekday a week before.",
}

// Words is what s is, in a title and a line, from fixed words only.
func Words(s Spot) (title, line string) {
	line = lines[s.Kind]
	switch s.Kind {
	case PressFailed:
		m := pressed.FindStringSubmatch(s.What)
		if m == nil {
			return "", ""
		}
		at := "`" + m[1] + " " + m[2] + "`"
		if m[3] == Repeated {
			return "People press " + at + " again and again", "One person sent the same form 3 times within a minute, so the first press likely looked like it did nothing."
		}
		return "Mergepace refuses " + at + " with " + m[3], "A form people sent was refused, so the page let them send something that can't work, or didn't say why."
	case SlowPage:
		return "`" + s.What + "` is slow", line
	case WrongDefault:
		name, way, _ := strings.Cut(s.What, " ")
		switch way {
		case "up", "down":
			return "Most teams turn `" + name + "` " + way, line
		}
		return "Most teams switch `" + name + "` " + way, line
	case NoEffect:
		return "`" + s.What + "` saves and changes nothing", line
	case WorseRelease:
		k, w, _ := strings.Cut(s.What, " ")
		t, _ := Words(Spot{Kind(k), w})
		return "A new version made it worse: " + t, line
	}
	return whats[s.Kind][s.What], line
}
