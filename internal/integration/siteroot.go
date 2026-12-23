package integration

import (
	"fmt"
	"net/url"
	"strings"
)

// CleanSiteRoot checks the address of a service's site that a person typed
// in: a public https address (CheckPublicURLAs, with w's words) with nothing
// after the host name; site names it for a person ("your Jira site"). It returns it as "https://host". The error says what
// to fix in plain words.
func CleanSiteRoot(v, site string, w URLWords) (string, error) {
	v = strings.TrimSpace(v)
	w.Sentence = true
	if err := CheckPublicURLAs(v, w); err != nil {
		return "", err
	}
	u, _ := url.Parse(v) // CheckPublicURLAs read it
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("Give the address of %s, like %s, with nothing after the name.", site, w.Example)
	}
	return "https://" + u.Host, nil
}
