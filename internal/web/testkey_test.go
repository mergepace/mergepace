package web

import (
	"crypto/rand"
	"crypto/rsa"
	"os"
	"strings"
	"sync"
	"testing"
)

// testRSAKey is the one 2048-bit RSA key the tests of this package sign with
// (a GitHub App's key, say), made once: making one takes a while, and none
// of these tests needs a key of its own (#2223).
var testRSAKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// testAppKey is testRSAKey, failing t when it couldn't be made.
func testAppKey(t testing.TB) *rsa.PrivateKey {
	t.Helper()
	key, err := testRSAKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// ownKeyFiles is the short list of test files that may make a key of their own,
// each with its reason: only a test that proves a different key is refused
// needs one.
var ownKeyFiles = map[string]string{}

// A key takes a while to make, and 26 of them were a third of this package's
// test time (#398): every other test signs with testAppKey.
func TestOnlyOneTestKey(t *testing.T) {
	t.Parallel()
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, "_test.go") || name == "testkey_test.go" || ownKeyFiles[name] != "" {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "rsa.GenerateKey(") {
			t.Errorf("%s makes its own key: use testAppKey(t), or add the file to ownKeyFiles with why it needs a second key", name)
		}
	}
}
