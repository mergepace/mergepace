package config

import (
	"strings"
	"testing"
)

func TestDocSignInsListed(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), FileName, []byte("doc_sign_in:\n  - source: googledocs\n    app_id: 123.apps.example\n    secret_env: GOOGLE_DOCS_SECRET\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.DocSignIns) != 1 || c.DocSignIns[0] != (DocSignIn{Source: "googledocs", AppID: "123.apps.example", SecretEnv: "GOOGLE_DOCS_SECRET"}) {
		t.Fatalf("%+v", c.DocSignIns)
	}
	if len(Default().DocSignIns) != 0 {
		t.Error("a sign-in app is set by default")
	}
}

func TestDocSignInsRefused(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		"doc_sign_in:\n  - app_id: a\n    secret_env: S\n":                                                                       "needs source",
		"doc_sign_in:\n  - source: googledocs\n    secret_env: S\n":                                                              "needs app_id",
		"doc_sign_in:\n  - source: googledocs\n    app_id: a\n":                                                                  "needs secret_env",
		"doc_sign_in:\n  - source: googledocs\n    app_id: a\n    secret_env: \"sk-live 123\"\n":                                 "needs secret_env",
		"doc_sign_in:\n  - {source: googledocs, app_id: a, secret_env: S}\n  - {source: googledocs, app_id: b, secret_env: T}\n": "listed twice",
	} {
		if _, err := parse(Default(), FileName, []byte(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", body, err, want)
		}
	}
}
