package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/helperuse"
)

// #274: the helper's other uses are all on where a helper is set and all
// off with rules only; a switch set to off stays off, one Mergepace can't
// read counts as off, and on never turns a use on with rules only.
func TestHelperUsesInForce(t *testing.T) {
	t.Parallel()
	withHelper := func(h, conn string, uses HelperUses) Config {
		return Config{Recovery: Recovery{Helper: h, Connection: conn}, HelperUses: uses}
	}
	all := helperuse.Uses
	for name, tc := range map[string]struct {
		c    Config
		want []helperuse.Use
	}{
		"rules only":                  {withHelper("", "", HelperUses{}), nil},
		"rules only, every switch on": {withHelper("rules", "", HelperUses{"on", "on", "on", "on", "on"}), nil},
		"a model with no connection":  {withHelper("model", "", HelperUses{}), nil},
		"the hosted model":            {withHelper("hosted", "", HelperUses{}), all},
		"your own model key":          {withHelper("model", "c-1", HelperUses{}), all},
		"your own agent":              {withHelper("agent", "a-1", HelperUses{TokenReport: " ON "}), all},
		"one off":                     {withHelper("hosted", "", HelperUses{TaskFiles: "off"}), []helperuse.Use{helperuse.TokenReport, helperuse.ApproverSummary, helperuse.PromptSuggestions, helperuse.Errors}},
		"unreadable counts as off":    {withHelper("hosted", "", HelperUses{TokenReport: "yes", PromptSuggestions: "maybe"}), []helperuse.Use{helperuse.TaskFiles, helperuse.ApproverSummary, helperuse.Errors}},
		"errors off":                  {withHelper("hosted", "", HelperUses{Errors: "off"}), []helperuse.Use{helperuse.TokenReport, helperuse.TaskFiles, helperuse.ApproverSummary, helperuse.PromptSuggestions}},
		"errors unreadable":           {withHelper("hosted", "", HelperUses{Errors: "sure"}), []helperuse.Use{helperuse.TokenReport, helperuse.TaskFiles, helperuse.ApproverSummary, helperuse.PromptSuggestions}},
		"rules only, errors on":       {withHelper("rules", "", HelperUses{Errors: "on"}), nil},
		"every switch off":            {withHelper("hosted", "", HelperUses{"off", "OFF", "off", "off", "off"}), nil},
	} {
		if got := tc.c.HelperUsesInForce(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if (Config{Recovery: Recovery{Helper: "hosted"}}).HelperUse("reviews") {
		t.Error("a use Mergepace doesn't know is on")
	}
	// The defaults: nothing set, so the uses follow the helper (rules only
	// on a server without the hosted model).
	if got := Default().HelperUsesInForce(); got != nil {
		t.Errorf("defaults: %v, want none with rules only", got)
	}
	// suggestions.apply has no say: auto never turns a use on or applies
	// anything (helperuse keeps every suggestion waiting for a person).
	c := withHelper("rules", "", HelperUses{})
	c.Suggestions.Apply = SuggestionsAuto
	if got := c.HelperUsesInForce(); got != nil {
		t.Errorf("suggestions.apply auto: %v", got)
	}
}

func TestHelperUsesErrors(t *testing.T) {
	t.Parallel()
	for _, h := range []HelperUses{{}, {"on", "off", " On ", "OFF", "on"}} {
		if err := HelperUsesError(h); err != nil {
			t.Errorf("%+v: %v", h, err)
		}
	}
	for want, h := range map[string]HelperUses{
		"helper_uses.token_report":       {TokenReport: "yes"},
		"helper_uses.task_files":         {TaskFiles: "true"},
		"helper_uses.approver_summary":   {ApproverSummary: "1"},
		"helper_uses.prompt_suggestions": {PromptSuggestions: "always"},
		"helper_uses.errors":             {Errors: "yes"},
	} {
		if err := HelperUsesError(h); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// The file is refused with the same words, and read when it is right.
	c := Default()
	c.HelperUses.TaskFiles = "sometimes"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "helper_uses.task_files") {
		t.Fatalf("Validate: %v", err)
	}
}

// #274: the switches are read from .mergepace.yml.
func TestHelperUsesFromTheFile(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), ".mergepace.yml", []byte("recovery:\n  helper: hosted\nhelper_uses:\n  task_files: off\n  approver_summary: on\n  errors: off\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.HelperUse(helperuse.TaskFiles) || !c.HelperUse(helperuse.ApproverSummary) || !c.HelperUse(helperuse.TokenReport) || c.HelperUse(helperuse.Errors) {
		t.Fatalf("from the file: %+v in force %v", c.HelperUses, c.HelperUsesInForce())
	}
}
