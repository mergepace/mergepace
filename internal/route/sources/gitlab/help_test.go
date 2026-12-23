package gitlab

import (
	"strings"
	"testing"
)

// GitLab.com's free plan has no project access tokens, so the token's help
// must say to use a personal access token there.
func TestTokenHelpNamesPersonalTokenForFreePlan(t *testing.T) {
	t.Parallel()
	secrets := Spec().Secrets
	if len(secrets) != 1 || secrets[0].Key != SecToken {
		t.Fatalf("secrets = %+v, want only the token", secrets)
	}
	help := secrets[0].Help
	for _, want := range []string{"project access token", "free plan", "personal access token", "api scope"} {
		if !strings.Contains(help, want) {
			t.Errorf("token help %q lacks %q", help, want)
		}
	}
}
