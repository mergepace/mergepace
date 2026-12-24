package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notifier/email"
	"github.com/mergepace/mergepace/internal/web"
)

// #6495: email is on with the mail server and a database, and alert emails
// also need one alert address (#45: without it people still choose their
// own); otherwise off, with one plain line saying what to set
// (never the mail server's password).
func TestAlertEmailFrom(t *testing.T) {
	t.Parallel()
	const smtp = "smtp://user:secret-pw@mail.example.com:587"
	cases := []struct {
		name    string
		env     map[string]string
		keeper  *persister
		on      bool
		to      string
		logSays string
	}{
		{"nothing set", nil, &persister{}, false, "", ""},
		{"no alert address", map[string]string{email.EnvURL: smtp}, &persister{}, true, "", EnvAlertEmail},
		{"no mail server", map[string]string{EnvAlertEmail: "ops@example.com"}, &persister{}, false, "", email.EnvURL},
		{"bad alert address", map[string]string{email.EnvURL: smtp, EnvAlertEmail: "Ops <ops@example.com>"}, &persister{}, true, "", "isn't one email address"},
		{"no database", map[string]string{email.EnvURL: smtp, EnvAlertEmail: "ops@example.com"}, nil, false, "", "DATABASE_URL"},
		{"all set", map[string]string{email.EnvURL: smtp, EnvAlertEmail: " ops@example.com "}, &persister{}, true, "ops@example.com", ""},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		a := alertEmailFrom(func(k string) string { return c.env[k] }, c.keeper, slog.New(slog.NewTextHandler(&buf, nil)))
		if (a != nil) != c.on {
			t.Errorf("%s: on %v, want %v", c.name, a != nil, c.on)
			continue
		}
		if c.logSays != "" && !strings.Contains(buf.String(), c.logSays) {
			t.Errorf("%s: log %q lacks %q", c.name, buf.String(), c.logSays)
		}
		if c.logSays == "" && buf.Len() != 0 {
			t.Errorf("%s: logged %q", c.name, buf.String())
		}
		if strings.Contains(buf.String(), "secret-pw") {
			t.Errorf("%s: the password is in the log", c.name)
		}
		if a == nil {
			continue
		}
		if a.To != c.to || !a.Notifier.On() {
			t.Errorf("%s: to %q, notifier on %v", c.name, a.To, a.Notifier.On())
		}
		// The database isn't open yet: nothing is claimed, so nothing is sent.
		if _, err := a.Keys.ClaimEventOnce(context.Background(), "r", "k", time.Now()); !errors.Is(err, web.ErrNoDatabase) {
			t.Errorf("%s: claim without a database: %v", c.name, err)
		}
		if err := a.Keys.ForgetEventOnce(context.Background(), "r", "k"); !errors.Is(err, web.ErrNoDatabase) {
			t.Errorf("%s: forget without a database: %v", c.name, err)
		}
	}
}
