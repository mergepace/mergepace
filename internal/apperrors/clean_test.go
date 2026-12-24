package apperrors

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// #577: before an error's text goes to the helper, emails, addresses,
// keys and tokens, numbers over 4 digits, IDs and quoted text are
// replaced, also when they are split, encoded or in another language.
// Each case names what must be gone and the mark that takes its place.
func TestCleanTakesOut(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		gone []string
		mark string
	}{
		// Emails.
		{"user john.doe@example.com not found", []string{"john", "example.com"}, cleanEmail},
		{"user john.doe @ example.com not found", []string{"john", "example"}, cleanEmail},
		{"john(at)example(dot)com failed", []string{"john", "example"}, cleanEmail},
		{"write to j.smith [at] mail [dot] org", []string{"smith", "mail ", "org"}, cleanEmail},
		{"mail to user%40example.com bounced", []string{"user", "example"}, cleanEmail},
		{"mail to user%2540example.com bounced", []string{"example"}, cleanEmail},
		{"HTML a&#64;b.com and a&commat;c.com", []string{"a&#64;b", "b.com", "c.com"}, cleanEmail},
		{`escaped a\u0040b.com`, []string{"b.com"}, cleanEmail},
		{"wide ｊｏｈｎ＠ｅｘａｍｐｌｅ．ｃｏｍ here", []string{"ｊｏｈｎ", "john", "example"}, cleanEmail},
		{"mail to josé@exemple.fr failed", []string{"josé", "exemple"}, cleanEmail},
		{"почта иван@пример.рф не найдена", []string{"иван", "пример"}, cleanEmail},
		{"邮箱 张伟@例子.中国 无效", []string{"张伟", "例子"}, cleanEmail},
		{"zero\u200bwidth jo\u200bhn@exa\u200bmple.com", []string{"john", "example"}, cleanEmail},
		// Addresses.
		{"GET https://api.example.com/users/42?x=1 500", []string{"api.example.com", "users/42"}, cleanAddress},
		{"open www.private-site.net/page failed", []string{"private-site"}, cleanAddress},
		{"connect 10.0.0.12:5432 refused", []string{"10.0.0.12", "5432"}, cleanAddress},
		{"connect fe80::1ff:fe23:4567:890a refused", []string{"fe80", "890a"}, cleanAddress},
		{"from 2001:db8::8a2e:370:7334 denied", []string{"2001", "7334"}, cleanAddress},
		{"host db.internal.corp is down", []string{"db.internal"}, cleanAddress},
		{"no route to billing.acme.io:8443", []string{"billing", "acme"}, cleanAddress},
		{"ftp://files.example.org/x failed", []string{"files.example"}, cleanAddress},
		{"ship to 123 Main Street, Springfield", []string{"123 Main"}, cleanAddress},
		{"livraison 12 rue de la Paix", []string{"12 rue"}, cleanAddress},
		{"Lieferung 7 Hauptstraße fehlgeschlagen", []string{"7 Haupt"}, cleanAddress},
		{"postal H2X 1Y4 unknown", []string{"H2X", "1Y4"}, cleanAddress},
		{"postcode SW1A 1AA unknown", []string{"SW1A"}, cleanAddress},
		{"device 00:1a:2b:3c:4d:5e offline", []string{"1a:2b", "4d:5e"}, cleanAddress},
		// Keys and tokens.
		{"Authorization: Bearer abcdef123456", []string{"abcdef123456"}, cleanKey},
		{"password=hunter2 rejected", []string{"hunter2"}, cleanKey},
		{"Password: Tr0ub4dor&3 wrong", []string{"Tr0ub4dor"}, cleanKey},
		{"the password is opensesame", []string{"opensesame"}, cleanKey},
		{"api_key=abcd1234efgh5678 invalid", []string{"abcd1234"}, cleanKey},
		{"token is eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJl", []string{"eyJ", "c2lnbmF0dXJl"}, cleanKey},
		{"key " + fakeKey("sk_", "live_", "x9Q2mZ7tR4bW8kL1") + " leaked", []string{"x9Q2mZ7"}, cleanKey},
		{fakeKey("AK", "IA", "QZ7X3EXAMPLE9") + " used", []string{"QZ7X3"}, cleanKey},
		{fakeKey("gh", "p_", "aBcDeFgHiJ0123") + " refused", []string{"aBcDeFg"}, cleanKey},
		{"slack xoxb-123456789012-abcdefABCDEF failed", []string{"123456789012", "abcdefABCDEF"}, cleanKey},
		{"secret: s3cr3t-v4lu3 expired", []string{"s3cr3t"}, cleanKey},
		{"session=abcd1234efgh dropped", []string{"abcd1234efgh"}, cleanKey},
		{"Cookie: sid=9f8e7d6c5b4a; path=/", []string{"9f8e7d6c5b4a"}, cleanKey},
		{"blob am9obkBleGFtcGxlLmNvbQ== bad", []string{"am9obkBleGFtcGxl"}, cleanKey},
		{"hash deadbeef0123456789abcdef mismatch", []string{"deadbeef0123"}, cleanKey},
		{fakeKey("-----BEGIN ", "PRIVATE KEY", "----- MIIEvQIBADANBg -----END -----"), []string{"MIIEvQIBADANBg"}, cleanKey},
		{"mot de passe: motdepasse99 refusé", []string{"motdepasse99"}, cleanKey},
		{"пароль: qwerty123 неверный", []string{"qwerty123"}, cleanKey},
		{"Passwort=geheim42 falsch", []string{"geheim42"}, cleanKey},
		{"密码=abc12345 错误", []string{"abc12345"}, cleanKey},
		{"token %3D%20abc123def456 (encoded)", []string{"abc123def456"}, cleanKey},
		// Numbers over 4 digits.
		{"card 4111 1111 1111 1111 declined", []string{"4111", "1111"}, cleanNumber},
		{"card 4111-1111-1111-1111 declined", []string{"4111", "1111"}, cleanNumber},
		{"phone +1 (555) 123-4567 busy", []string{"555", "4567"}, cleanNumber},
		{"amount 1,234,567.89 too high", []string{"234", "567"}, cleanNumber},
		{"пользователь 123456 не найден", []string{"123456"}, cleanNumber},
		{"wide １２３４５ digits", []string{"１２３４５", "12345"}, cleanNumber},
		{"arabic ١٢٣٤٥ digits", []string{"١٢٣٤٥"}, cleanNumber},
		{"date 2026-12-24 bad", []string{"2026", "12-24"}, cleanNumber},
		{"sin 046 454 286 invalid", []string{"046", "454", "286"}, cleanNumber},
		{"encoded %31%32%33%34%35%36 here", []string{"123456"}, cleanNumber},
		// IDs.
		{"request 550e8400-e29b-41d4-a716-446655440000 failed", []string{"550e8400", "446655440000"}, cleanID},
		{"order 9821 not paid", []string{"9821"}, cleanID},
		{"user #77 banned", []string{"77"}, cleanID},
		{"see #4521 for more", []string{"4521"}, cleanID},
		{"id cus_ABC123xyz unknown", []string{"ABC123xyz"}, cleanID},
		{"customer: cust-8812 missing", []string{"8812"}, cleanID},
		{"номер 4711 не найден", []string{"4711"}, cleanID},
		{"numéro 3141 invalide", []string{"3141"}, cleanID},
		{"for abc12345def gone", []string{"abc12345def"}, cleanID},
		// Quoted text.
		{"cannot read properties of undefined (reading 'email')", []string{"email"}, cleanQuoted},
		{`unknown name "Alice Martin" in form`, []string{"Alice", "Martin"}, cleanQuoted},
		{"bad value `rm -rf` sent", []string{"rm -rf"}, cleanQuoted},
		{"bad “curly quotes” here", []string{"curly"}, cleanQuoted},
		{"Fehler „geheimer Name“ hier", []string{"geheimer"}, cleanQuoted},
		{"erreur « nom secret » ici", []string{"secret"}, cleanQuoted},
		{"ошибка «секрет» здесь", []string{"секрет"}, cleanQuoted},
		{"エラー「山田太郎」です", []string{"山田太郎"}, cleanQuoted},
		{"错误《张三》出现", []string{"张三"}, cleanQuoted},
		{`unclosed "quote goes on and on`, []string{"goes on"}, cleanQuoted},
		{"HTML &quot;Bob Smith&quot; rejected", []string{"Bob", "Smith"}, cleanQuoted},
		{`escaped \u0022Jane Doe\u0022 rejected`, []string{"Jane", "Doe"}, cleanQuoted},
		{"multi\nline \"Jane\nDoe\" text", []string{"Jane", "Doe"}, cleanQuoted},
	}
	if len(cases) < 60 {
		t.Fatalf("only %d examples: the task asks for at least 60", len(cases))
	}
	for _, c := range cases {
		got := Clean(c.in)
		for _, g := range c.gone {
			if strings.Contains(got, g) {
				t.Errorf("Clean(%q) = %q: %q is still in it", c.in, got, g)
			}
		}
		if !strings.Contains(got, c.mark) {
			t.Errorf("Clean(%q) = %q: want %s in it", c.in, got, c.mark)
		}
	}
}

// fakeKey joins parts of a made-up key, so no whole one is written in
// the code for a secret scanner to find.
func fakeKey(parts ...string) string { return strings.Join(parts, "") }

// Names from the code and plain words stay, so the helper can still read
// what went wrong.
func TestCleanKeepsNames(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"TypeError: cannot read properties of undefined",
		"std::io::Error at Foo::bar in main.go line 42",
		"x86_64 utf8 sha256 int64 Http2Server failed",
		"it can't open the file, and the user's cart is empty",
		"version 1.2.3 failed at line 12 col 34",
		"passwords are hard, auth failed for token",
		"NullPointerException in OrderService.checkout",
		"la connexion a échoué après 3 essais",
		"Verbindung nach 30 Sekunden abgebrochen",
	} {
		if got := Clean(s); got != s {
			t.Errorf("Clean(%q) = %q, want it unchanged", s, got)
		}
	}
}

// The cleaned text is one line of at most MaxHelperText characters, never
// cut inside a character or one of Clean's marks; empty stays empty.
func TestCleanBounds(t *testing.T) {
	t.Parallel()
	if got := Clean(""); got != "" {
		t.Errorf("Clean(\"\") = %q", got)
	}
	long := strings.Repeat("é", 450) + " " + strings.Repeat("user a@b.com ", 20)
	got := Clean(long)
	if n := utf8.RuneCountInString(got); n > MaxHelperText || !utf8.ValidString(got) {
		t.Fatalf("cleaned to %d characters (valid %v), want at most %d", n, utf8.ValidString(got), MaxHelperText)
	}
	if i := strings.LastIndexByte(got, '['); i >= 0 && !strings.Contains(got[i:], "]") {
		t.Errorf("cut inside a mark: %q", got[max(0, len(got)-20):])
	}
	if got := Clean("one\ntwo\r\nthree\tfour\u2028five"); got != "one two three four five" {
		t.Errorf("not one line: %q", got)
	}
}

// An escape past the last character, or of a surrogate half, is left as
// written rather than turned into a character it isn't.
func TestCleanKeepsBadEscapes(t *testing.T) {
	t.Parallel()
	for _, s := range []string{`bad \u{110000} escape`, `bad \u{FFFFFF} escape`, `bad \uD800 escape`} {
		if got := decodeText(s); got != s {
			t.Errorf("decodeText(%q) = %q, want it unchanged", s, got)
		}
	}
	if got := decodeText(`ok \u{10FFFF}`); got != "ok \U0010FFFF" {
		t.Errorf("decodeText kept the last character's escape: %q", got)
	}
}
