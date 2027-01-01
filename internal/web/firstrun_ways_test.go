package web

import (
	"strings"
	"testing"
)

// #1792: step 2 first asks how the agents work today; the address says which
// was picked, and each pick leads to the steps that exist.
func TestFirstRunWaysQuestionAndPicks(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	base := site.URL + "/start?repo=acme/app&step=agent"

	ask := pageOK(t, browser, base)
	for _, want := range []string{
		"How do your agents work today?",
		"They already open pull requests", "Mergepace merges the good ones. Nothing to connect.",
		"I want Mergepace to give them tasks", "Connect one agent.",
		"I don&#39;t have a coding agent yet", "See how to get one.",
		`name="way" value="own"`, `name="way" value="tasks"`, `name="way" value="none"`,
	} {
		if !strings.Contains(ask, want) {
			t.Errorf("the question lacks %q\n%s", want, ask)
		}
	}
	if strings.Contains(ask, "Waiting for your agent") || strings.Contains(ask, `hx-trigger="every`) {
		t.Errorf("the question waits for an agent\n%s", ask)
	}

	tasks := pageOK(t, browser, base+"&way=tasks")
	for _, want := range []string{"Connect your first agent", "Waiting for your agent to connect", "My own script, the guide, another repository", "I run my own script",
		"It will say there's no task yet. That's right: it means the connection works.",
		`&amp;way=tasks"`, `href="/start?repo=acme%2Fapp&amp;step=agent">Back</a>`} {
		if !strings.Contains(tasks, want) {
			t.Errorf("tasks pick lacks %q\n%s", want, tasks)
		}
	}
	if strings.Contains(tasks, "My agents already open pull requests") {
		t.Errorf("the old land button is still there\n%s", tasks)
	}

	own := pageOK(t, browser, base+"&way=own")
	if screenOf(own) != stepLand || !strings.Contains(own, `href="/start?repo=acme%2Fapp&amp;step=agent">Back</a>`) {
		t.Errorf("own pick\n%s", own)
	}

	none := pageOK(t, browser, base+"&way=none")
	if !strings.Contains(none, `href="/docs/getting-started"`) || !strings.Contains(none, ">Back</a>") || strings.Contains(none, `hx-trigger="every`) {
		t.Errorf("none pick\n%s", none)
	}

	if odd := pageOK(t, browser, base+"&way=bogus"); !strings.Contains(odd, "How do your agents work today?") {
		t.Errorf("an unknown pick must show the question\n%s", odd)
	}
}
