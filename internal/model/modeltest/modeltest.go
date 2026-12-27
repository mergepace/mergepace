// Package modeltest is the model area's conformance kit: every model
// adapter's test calls Run. It runs the integrations kit
// (integrationtest.Run: secrets kept out, no private addresses, time
// limits, rate limits, outages, a sound Spec) and then the model checks:
// the reply's text and usage are read, the key travels only in a header,
// a refused key says so without the key, an empty reply is an error,
// nothing is sent without a key or a model, a long reply is cut, and the
// request is one newer models accept.
package modeltest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/model"
)

// Adapter is what Run needs of an adapter under test.
type Adapter struct {
	// New makes the adapter calling through c.
	New func(c *integration.Client) model.Model
	// Config is a connection pointed at the fake at url, with key.
	Config func(url, key string) model.Config
	// Reply is a successful reply body that carries text and the usage
	// in and out, as the service writes it.
	Reply func(text string, in, out int) string
	// TokensField is the request's limit on the reply: "max_tokens" when
	// empty. An adapter that sends another name (max_completion_tokens)
	// says so, and the kit checks that one is sent and not max_tokens.
	TokensField string
}

type seen struct {
	mu     sync.Mutex
	url    string
	header http.Header
	body   string
	n      int
}

func (s *seen) record(r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.url, s.header, s.body = r.URL.String(), r.Header.Clone(), string(b)
	s.n++
}

// Run checks a model adapter.
func Run(t *testing.T, a Adapter) {
	t.Helper()
	spec := a.New(nil).Spec()
	if spec.Area != integration.AreaModel {
		t.Fatalf("the adapter's area is %q, want %q", spec.Area, integration.AreaModel)
	}
	integrationtest.Run(t, spec, func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		f.Answer = func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, a.Reply("fine", 1, 1))
		}
		m := a.New(f.Client)
		cfg := a.Config(f.URL+"/api?m="+f.Marker, f.Secret)
		return func(ctx context.Context) (string, error) {
			ans, err := m.Ask(ctx, cfg, "system words", "user words")
			return ans.Text, err
		}
	})

	start := func(t *testing.T, h func(s *seen) http.HandlerFunc) (model.Model, *integrationtest.Fake, *seen) {
		f := integrationtest.Start(t, spec)
		s := &seen{}
		f.Serve(h(s))
		return a.New(f.Client), f, s
	}
	ok := func(text string, in, out int) func(s *seen) http.HandlerFunc {
		return func(s *seen) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				s.record(r)
				io.WriteString(w, a.Reply(text, in, out))
			}
		}
	}

	t.Run("reads the reply and usage", func(t *testing.T) {
		m, f, s := start(t, ok(`{"ok": true}`, 120, 7))
		ans, err := m.Ask(context.Background(), a.Config(f.URL, f.Secret), "the system text", "the user text")
		if err != nil {
			t.Fatal(err)
		}
		if ans.Text != `{"ok": true}` || ans.Usage != (model.Usage{In: 120, Out: 7}) {
			t.Fatalf("Ask = %+v", ans)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !strings.Contains(s.body, "the system text") || !strings.Contains(s.body, "the user text") {
			t.Fatalf("the question isn't in the request: %s", s.body)
		}
		if strings.Contains(s.body, f.Secret) || strings.Contains(s.url, f.Secret) {
			t.Fatal("the key is in the request's body or address")
		}
		inHeader := false
		for _, vs := range s.header {
			for _, v := range vs {
				inHeader = inHeader || strings.Contains(v, f.Secret)
			}
		}
		if !inHeader {
			t.Fatal("the key isn't sent in a header")
		}
	})

	t.Run("test call", func(t *testing.T) {
		m, f, s := start(t, ok(`{"ok": true}`, 1, 1))
		if err := m.Test(context.Background(), a.Config(f.URL, f.Secret)); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.n != 1 {
			t.Fatalf("Test made %d calls, want 1", s.n)
		}
	})

	t.Run("request newer models accept", func(t *testing.T) {
		newerModelsAccept(t, a, func(t *testing.T) (model.Model, *integrationtest.Fake, *seen) {
			return start(t, ok("fine", 1, 1))
		})
	})

	t.Run("refused key", func(t *testing.T) {
		m, f, _ := start(t, func(s *seen) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				s.record(r)
				http.Error(w, `{"error":"bad key `+r.Header.Get("Authorization")+`"}`, http.StatusUnauthorized)
			}
		})
		err := m.Test(context.Background(), a.Config(f.URL, f.Secret))
		if err == nil || !strings.Contains(err.Error(), "key") || strings.Contains(err.Error(), f.Secret) {
			t.Fatalf("refused key: %v", err)
		}
	})

	t.Run("empty reply", func(t *testing.T) {
		m, f, _ := start(t, ok("  ", 1, 0))
		if _, err := m.Ask(context.Background(), a.Config(f.URL, f.Secret), "s", "u"); err == nil {
			t.Fatal("an empty reply wasn't an error")
		}
	})

	t.Run("long reply is cut", func(t *testing.T) {
		m, f, _ := start(t, ok(strings.Repeat("é", model.MaxAnswerBytes), 1, 1))
		ans, err := m.Ask(context.Background(), a.Config(f.URL, f.Secret), "s", "u")
		if err != nil {
			t.Fatal(err)
		}
		if len(ans.Text) > model.MaxAnswerBytes || !strings.HasPrefix(ans.Text, "éé") || strings.ContainsRune(ans.Text, '\uFFFD') {
			t.Fatalf("reply of %d bytes, not cut on a whole character", len(ans.Text))
		}
	})

	t.Run("nothing sent without a key or a model", func(t *testing.T) {
		m, f, s := start(t, ok("x", 1, 1))
		noKey := a.Config(f.URL, "")
		noModel := a.Config(f.URL, f.Secret)
		noModel.Model = ""
		for _, cfg := range []model.Config{noKey, noModel} {
			if _, err := m.Ask(context.Background(), cfg, "s", "u"); err == nil {
				t.Fatalf("no error for %+v", model.Config{URL: cfg.URL, Model: cfg.Model})
			}
		}
		badURL := a.Config("http://example.com", f.Secret)
		if _, err := m.Ask(context.Background(), badURL, "s", "u"); err == nil {
			t.Fatal("a plain http:// address was used")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.n != 0 {
			t.Fatalf("%d calls sent for connections that can't work", s.n)
		}
	})
}

// Newer models refuse any request that sets temperature, and think
// before they answer, which counts toward max_tokens: neither may stop
// an answer.
func newerModelsAccept(t *testing.T, a Adapter, start func(*testing.T) (model.Model, *integrationtest.Fake, *seen)) {
	t.Helper()
	for name, text := range map[string]int{"ask": model.MaxOutputTokens, "test": model.TestOutputTokens} {
		m, f, s := start(t)
		cfg := a.Config(f.URL, f.Secret)
		var err error
		if name == "ask" {
			_, err = m.Ask(context.Background(), cfg, "s", "u")
		} else {
			err = m.Test(context.Background(), cfg)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s.mu.Lock()
		var sent map[string]any
		err = json.Unmarshal([]byte(s.body), &sent)
		s.mu.Unlock()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, field := range []string{"temperature", "top_p", "top_k"} {
			if v, set := sent[field]; set {
				t.Errorf("%s: the request sets %s to %v", name, field, v)
			}
		}
		field, other := "max_tokens", "max_completion_tokens"
		if a.TokensField != "" {
			field, other = a.TokensField, "max_tokens"
		}
		if got, want := sent[field], float64(text+model.ThinkingRoom); got != want {
			t.Errorf("%s: %s = %v, want %v", name, field, got, want)
		}
		if a.TokensField != "" {
			if v, set := sent[other]; set {
				t.Errorf("%s: the request also sets %s to %v", name, other, v)
			}
		}
	}
}

// ChatCompletionsReply is the chat-completions answer body the adapters on
// that API share: the text and the token counts.
func ChatCompletionsReply(text string, in, out int) string {
	b, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}}},
		"usage":   map[string]int{"prompt_tokens": in, "completion_tokens": out},
	})
	return string(b)
}

// ChatCompletionsConfig is the config the chat-completions adapters' tests use.
func ChatCompletionsConfig(url, key string) model.Config {
	return model.Config{URL: url + "/v1", Model: "a-model", Key: key}
}

// RunRegisteredWithItsOwnAddress checks an adapter with its own address: it is
// registered by name in the model area, and a model and a key are all a
// workspace gives.
func RunRegisteredWithItsOwnAddress(t *testing.T, name, title, defaultURL string) {
	t.Helper()
	m, ok := model.Registry.Lookup(name)
	if !ok || m.Spec().Area != integration.AreaModel || m.Spec().Title != title {
		t.Fatal("not registered by name in the model area")
	}
	if err := m.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	for _, o := range m.Spec().Options {
		if o.Key == "url" && o.Default != defaultURL {
			t.Fatalf("address default = %q", o.Default)
		}
	}
	if err := model.Check(model.Config{Model: "m", Key: "k"}, defaultURL); err != nil {
		t.Fatalf("a model and a key aren't enough: %v", err)
	}
}

// RunNamedChatCompletions runs the conformance kit and the registration check
// for an adapter on the chat-completions API with its own address.
func RunNamedChatCompletions(t *testing.T, newModel func(*integration.Client) model.Model, tokensField, name, title, defaultURL string) {
	t.Helper()
	Run(t, Adapter{New: newModel, Config: ChatCompletionsConfig, TokensField: tokensField, Reply: ChatCompletionsReply})
	t.Run("registered with its own address", func(t *testing.T) {
		t.Parallel()
		RunRegisteredWithItsOwnAddress(t, name, title, defaultURL)
	})
}
