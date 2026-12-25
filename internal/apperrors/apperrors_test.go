package apperrors

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// The webhook's Spec passes the integrations' checks, in its own area, and
// keeps one secret Mergepace makes.
func TestWebhookSpec(t *testing.T) {
	t.Parallel()
	spec := Webhook{}.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Area != integration.AreaErrorTool || len(spec.Secrets) != 1 || spec.Secrets[0].Key != SecretKey || !spec.Secrets[0].Made {
		t.Fatalf("spec: %+v", spec)
	}
	var r integration.Registry[integration.Connectable]
	integration.RegisterConnectableIn(&r, Webhook{})
	if tool, ok := testTools().Lookup(WebhookName); !ok || tool.Name() != WebhookName {
		t.Fatal("the webhook isn't among the tools")
	}
	if _, err := (Webhook{}).Test(context.Background(), integration.Connection{}); err == nil {
		t.Fatal("a connection with no secret tested fine")
	}
	if msg, err := (Webhook{}).Test(context.Background(), integration.Connection{Secrets: map[string]string{SecretKey: "s"}}); err != nil || msg == "" {
		t.Fatalf("test: %q %v", msg, err)
	}
}

// A signature is checked over the timestamp and the exact body, within
// Window; every way it fails is the same error.
func TestWebhookSigned(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	key, body := []byte("the secret"), []byte(`{"type":"E"}`)
	headers := func(sig, ts string) http.Header {
		h := http.Header{}
		h.Set(SigHeader, sig)
		h.Set(TimeHeader, ts)
		return h
	}
	sig, ts := sign.SignAt(key, body, now)
	h := headers(sig[:7]+strings.ToUpper(sig[7:]), ts)
	if !(Webhook{}).Headers(h) {
		t.Fatal("headers refused")
	}
	got, err := Webhook{}.Signed(key, h, body, now.Add(Window-time.Second))
	if err != nil || got != strings.ToLower(sig) {
		t.Fatalf("signed: %q %v", got, err)
	}
	for name, try := range map[string]struct {
		key, body []byte
		h         http.Header
		at        time.Time
	}{
		"other secret": {[]byte("other"), body, h, now},
		"no secret":    {nil, body, h, now},
		"other body":   {key, []byte(`{"type":"F"}`), h, now},
		"too late":     {key, body, h, now.Add(Window + time.Second)},
		"other time":   {key, body, headers(sig, "1"), now},
	} {
		if _, err := (Webhook{}).Signed(try.key, try.h, try.body, try.at); err != errNotSigned {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range []http.Header{headers("", ts), headers(sig, ""), headers("sha1="+sig[7:], ts), headers(sig+"0", ts), headers(sig, strings.Repeat("1", 13))} {
		if (Webhook{}).Headers(bad) {
			t.Errorf("headers %v accepted", bad)
		}
	}
}

// Only the format's fields are read: what a tool sends about people and
// requests never reaches a Report. One object or a list, at most
// MaxPerRequest; the wrong kind of value says which field.
func TestWebhookRead(t *testing.T) {
	t.Parallel()
	got, err := Webhook{}.Read([]byte(` {"type":"TypeError","file":"a.js","function":"f","text":"t","fatal":true,"version":"1","environment":"production",
		"group":"g","people":3,"count":4,"at":"2026-12-24T08:00:00Z","url":"https://tool.example/1",
		"user":{"email":"u@example.com"},"cookies":"c","headers":{"a":"b"},"request":{"body":"x"},"variables":{"v":"w"}} `))
	want := Report{Type: "TypeError", File: "a.js", Function: "f", Text: "t", Fatal: true, Version: "1", Environment: "production",
		Group: "g", People: 3, Count: 4, At: time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC), URL: "https://tool.example/1"}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("read: %v %+v", err, got)
	}
	if list, err := (Webhook{}).Read([]byte(`[{"type":"A"},{"type":"B"}]`)); err != nil || len(list) != 2 || list[1].Type != "B" {
		t.Fatalf("list: %v %+v", err, list)
	}
	tooMany := "[" + strings.TrimSuffix(strings.Repeat(`{"type":"A"},`, MaxPerRequest+1), ",") + "]"
	for _, bad := range []string{``, `[]`, `nope`, `{"type":"A"} {"type":"B"}`, tooMany} {
		if _, err := (Webhook{}).Read([]byte(bad)); err == nil {
			t.Errorf("%.40q read", bad)
		}
	}
	_, err = Webhook{}.Read([]byte(`{"type":"A","count":"many"}`))
	if bad, ok := err.(ErrBadBody); !ok || !strings.Contains(bad.Msg, `"count"`) {
		t.Fatalf("a count that isn't a number: %v", err)
	}
}

// tidy bounds every field: names on one line and cut, the text cut to
// MaxText, the count and people in range, a time ahead of now or too old
// is now, and a link that isn't http(s) is dropped. The kind keeps its
// name when only the text, the line or the version changes.
func TestTidy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	r, ok := Report{Type: " Type\nError ", File: strings.Repeat("é", MaxName+5), Text: "a\x00b\nc" + strings.Repeat("x", MaxText),
		Count: MaxCount + 1, People: -2, At: now.Add(time.Hour), URL: "javascript:alert(1)"}.tidy(now)
	if !ok || r.Type != "Type Error" || len([]rune(r.File)) != MaxName || !strings.HasPrefix(r.Text, "ab\nc") || len([]rune(r.Text)) != MaxText ||
		r.Count != MaxCount || r.People != 0 || !r.At.Equal(now) || r.URL != "" {
		t.Fatalf("tidy: %+v", r)
	}
	if r, _ := (Report{Type: "E", At: now.Add(-MaxAge - time.Hour)}).tidy(now); !r.At.Equal(now) || r.Count != 1 {
		t.Fatalf("an old time: %+v", r)
	}
	if _, ok := (Report{Type: " \t"}).tidy(now); ok {
		t.Fatal("a report with no type was kept")
	}
	a := Report{Type: "E", File: "app/a.js:12", Function: "f", Text: "one", Version: "1"}
	b := Report{Type: "E", File: "app/a.js:40", Function: "f", Text: "two", Version: "2"}
	if a.Key() != b.Key() || len(a.Key()) != 32 || a.Key() == (Report{Type: "E", File: "app/b.js", Function: "f"}).Key() {
		t.Fatalf("keys: %s %s", a.Key(), b.Key())
	}
	if (Report{Type: "E", Group: "g1"}).Key() == (Report{Type: "E", Group: "g2"}).Key() {
		t.Fatal("two groups share a key")
	}
	for env, want := range map[string]bool{"": true, "production": true, "PROD": true, "staging": false} {
		if (Report{Environment: env}).Production() != want {
			t.Errorf("environment %q", env)
		}
	}
}

// The answer says what was counted and why the rest wasn't, and a
// Connected never shows its secret.
func TestAnswerAndConnected(t *testing.T) {
	t.Parallel()
	if a := answer(3, 0, 0); a.Message != "Counted 3." || a.NotCounted != 0 {
		t.Fatalf("all counted: %+v", a)
	}
	if a := answer(1, 2, 1); a.NotCounted != 3 || !strings.Contains(a.Message, "2 not from production") || !strings.Contains(a.Message, "1 of a new kind") {
		t.Fatalf("some not counted: %+v", a)
	}
	c := Connected{ID: "c-1", Secret: "hush"}
	if strings.Contains(c.String(), "hush") || c.LogValue().String() != "c-1" {
		t.Fatalf("shown: %s %s", c.String(), c.LogValue())
	}
}
