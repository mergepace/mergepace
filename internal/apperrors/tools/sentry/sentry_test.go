package sentry_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/apperrors/tools"
	"github.com/mergepace/mergepace/internal/apperrors/tools/sentry"
	"github.com/mergepace/mergepace/internal/integration"
)

// alert is a saved example of an issue alert's event, with everything
// Sentry may send about people and requests. The stack lists the oldest
// call first.
const alert = `{
 "action":"triggered",
 "installation":{"uuid":"abc"},
 "data":{
  "triggered_rule":"All errors",
  "issue":{"id":"4711","count":"57","userCount":12,"level":"error"},
  "event":{
   "event_id":"e1","issue_id":"4711","title":"TypeError: total is undefined",
   "message":"total is undefined","level":"error","environment":"production","release":"shop@1.4.2",
   "web_url":"https://sentry.example/organizations/o/issues/4711/events/e1/",
   "datetime":"2026-12-24T10:00:00Z",
   "tags":[["environment","staging"],["release","other"],["browser","Chrome"]],
   "metadata":{"type":"TypeError","value":"total is undefined","filename":"meta.js","function":"meta"},
   "exception":{"values":[{"type":"TypeError","value":"total is undefined","stacktrace":{"frames":[
     {"filename":"app/main.js","function":"main","in_app":true},
     {"filename":"app/cart.js","function":"total","in_app":true},
     {"filename":"node_modules/lib/x.js","function":"deep","in_app":false}]}}]},
   "user":{"id":"u-77","email":"person@example.com","ip_address":"203.0.113.9","username":"pat"},
   "request":{"url":"https://shop.example/cart?token=SECRETQUERY","headers":[["Cookie","session=COOKIEVALUE"]],"cookies":[["s","COOKIEVALUE"]],"data":"CARDNUMBER"},
   "contexts":{"device":{"name":"PHONENAME"}},
   "breadcrumbs":{"values":[{"message":"CRUMB"}]}
  }
 }
}`

func read(t *testing.T, body string) apperrors.Report {
	t.Helper()
	got, err := sentry.Sentry{}.Read([]byte(body))
	if err != nil || len(got) != 1 {
		t.Fatalf("Read: %v, %v", got, err)
	}
	return got[0]
}

func TestReadsAnIssueAlert(t *testing.T) {
	t.Parallel()
	r := read(t, alert)
	want := apperrors.Report{Type: "TypeError", File: "app/cart.js", Function: "total", Group: "4711", Text: "total is undefined",
		Version: "shop@1.4.2", Environment: "production", People: 12, Count: 57,
		At: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), URL: "https://sentry.example/organizations/o/issues/4711/events/e1/"}
	if r != want {
		t.Errorf("got %+v\nwant %+v", r, want)
	}
}

func TestFatalAndTags(t *testing.T) {
	t.Parallel()
	r := read(t, `{"data":{"event":{"title":"boom","level":"fatal","tags":[["environment","production"],["release","v2"]]}}}`)
	if !r.Fatal || r.Environment != "production" || r.Version != "v2" || r.Type != "Error" || r.Text != "boom" || r.Count != 1 {
		t.Errorf("got %+v", r)
	}
}

// Nothing about people or requests is kept: the Report has no field for
// it, and none of it shows in what was read.
func TestDropsPeopleAndRequests(t *testing.T) {
	t.Parallel()
	r := read(t, alert)
	shown := strings.Join([]string{r.Type, r.File, r.Function, r.Group, r.Text, r.Version, r.Environment, r.URL}, " ")
	for _, s := range []string{"person@example.com", "203.0.113.9", "pat", "u-77", "SECRETQUERY", "COOKIEVALUE", "CARDNUMBER", "PHONENAME", "CRUMB"} {
		if strings.Contains(shown, s) {
			t.Errorf("%q was kept", s)
		}
	}
}

func TestNotAnAlert(t *testing.T) {
	t.Parallel()
	for _, b := range []string{``, `not json`, `{}`, `{"data":{"issue":{"id":"1"}}}`, `[1]`} {
		if _, err := (sentry.Sentry{}).Read([]byte(b)); err == nil {
			t.Errorf("%q read", b)
		} else if _, ok := err.(apperrors.ErrBadBody); !ok {
			t.Errorf("%q: error %T, want ErrBadBody", b, err)
		}
	}
}

func sig(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

// alertAt is the saved alert's own time: the now its signature checks use.
var alertAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func TestSigned(t *testing.T) {
	t.Parallel()
	s := sentry.Sentry{}
	good := sig("client-secret", alert)
	h := http.Header{sentry.SigHeader: {good}, sentry.ResourceHeader: {"event_alert"}}
	if !s.Headers(h) {
		t.Fatal("good headers refused")
	}
	got, err := s.Signed([]byte("client-secret"), h, []byte(alert), alertAt)
	if err != nil || got != good {
		t.Fatalf("Signed: %q, %v", got, err)
	}
	h.Set(sentry.SigHeader, strings.ToUpper(good))
	if _, err := s.Signed([]byte("client-secret"), h, []byte(alert), alertAt); err != nil {
		t.Errorf("upper-case hex refused: %v", err)
	}
	for name, c := range map[string]struct {
		secret, sig, body string
	}{
		"other secret": {"other", good, alert},
		"changed body": {"client-secret", good, alert + " "},
		"no secret":    {"", sig("", alert), alert},
		"empty":        {"client-secret", "", alert},
	} {
		hh := http.Header{sentry.SigHeader: {c.sig}}
		if _, err := s.Signed([]byte(c.secret), hh, []byte(c.body), alertAt); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	for name, hh := range map[string]http.Header{
		"no signature":   {sentry.ResourceHeader: {"event_alert"}},
		"short":          {sentry.SigHeader: {"abc"}, sentry.ResourceHeader: {"event_alert"}},
		"not hex":        {sentry.SigHeader: {strings.Repeat("z", 64)}, sentry.ResourceHeader: {"event_alert"}},
		"other resource": {sentry.SigHeader: {good}, sentry.ResourceHeader: {"installation"}},
	} {
		if s.Headers(hh) {
			t.Errorf("%s: headers accepted", name)
		}
	}
}

func TestSpecAndTest(t *testing.T) {
	t.Parallel()
	s := sentry.Sentry{}
	if err := s.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if s.Spec().Area != integration.AreaErrorTool || s.Spec().Secrets[0].Made {
		t.Errorf("spec: %+v", s.Spec())
	}
	if _, err := s.Test(context.Background(), integration.Connection{}); err == nil {
		t.Error("a connection without its secret passed Test")
	}
	if _, err := s.Test(context.Background(), integration.Connection{Secrets: map[string]string{apperrors.SecretKey: "x"}}); err != nil {
		t.Error(err)
	}
}

func TestRegistered(t *testing.T) {
	t.Parallel()
	r := tools.Tools()
	for _, n := range []string{apperrors.WebhookName, sentry.Name} {
		if _, ok := r.Lookup(n); !ok {
			t.Errorf("%s isn't in tools.Tools()", n)
		}
	}
}

// An alert's signed time must be near now, so one seen once can't be sent
// again after the hook forgets its signature; no time fails closed.
func TestSignedRefusesOldAlerts(t *testing.T) {
	t.Parallel()
	s := sentry.Sentry{}
	at := func(d string) string { return strings.Replace(alert, "2026-12-24T10:00:00Z", d, 1) }
	for name, c := range map[string]struct {
		body string
		ok   bool
	}{
		"fresh":           {alert, true},
		"a little old":    {at("2026-12-24T09:51:00Z"), true},
		"a little ahead":  {at("2026-12-24T10:04:00Z"), true},
		"fractional time": {at("2026-12-24T09:59:59.123456+00:00"), true},
		"too old":         {at("2026-12-24T09:49:59Z"), false},
		"too far ahead":   {at("2026-12-24T10:05:01Z"), false},
		"days old":        {at("2026-12-20T10:00:00Z"), false},
		"no datetime":     {strings.Replace(alert, `"datetime":"2026-12-24T10:00:00Z",`, "", 1), false},
		"bad datetime":    {at("yesterday"), false},
		"not json":        {"not json", false},
	} {
		h := http.Header{sentry.SigHeader: {sig("client-secret", c.body)}}
		_, err := s.Signed([]byte("client-secret"), h, []byte(c.body), alertAt)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want accepted %v", name, err, c.ok)
		}
	}
	if apperrors.SeenFor < 3*apperrors.Window {
		t.Errorf("SeenFor %v doesn't cover the accepted span", apperrors.SeenFor)
	}
}
