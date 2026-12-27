package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/modeltest"
)

func TestConformance(t *testing.T) {
	modeltest.Run(t, modeltest.Adapter{
		New:    func(c *integration.Client) model.Model { return &Kind{Client: c} },
		Config: func(url, key string) model.Config { return model.Config{URL: url + "/v1", Model: "a-model", Key: key} },
		Reply: func(text string, in, out int) string {
			b, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}}},
				"usage":   map[string]int{"prompt_tokens": in, "completion_tokens": out},
			})
			return string(b)
		},
	})
}

func TestRegisteredAndNeedsAnAddress(t *testing.T) {
	t.Parallel()
	if m, ok := model.Registry.Lookup(Name); !ok || m.Spec().Area != integration.AreaModel {
		t.Fatal("not registered in the model area")
	}
	if err := (&Kind{}).Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if err := model.Check(model.Config{Model: "m", Key: "k"}, ""); err != model.ErrNoURL {
		t.Fatalf("no address: %v", err)
	}
	if err := integration.CheckPublicURL(""); err == nil {
		t.Fatal("an empty address passed the option's check")
	}
}

// bodies serves the answers in order and keeps what was sent.
func bodies(t *testing.T, answers ...func(w http.ResponseWriter)) (*Kind, model.Config, func() []map[string]any) {
	t.Helper()
	k := &Kind{}
	f := integrationtest.Start(t, k.Spec())
	var mu sync.Mutex
	var sent []map[string]any
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		n := len(sent)
		sent = append(sent, m)
		mu.Unlock()
		answers[min(n, len(answers)-1)](w)
	})
	k.Client = f.Client
	return k, model.Config{URL: f.URL + "/v1", Model: "m", Key: f.Secret}, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), sent...)
	}
}

func fine(w http.ResponseWriter) {
	io.WriteString(w, `{"choices":[{"message":{"content":"fine"}}]}`)
}

func TestOtherSendsMaxTokensAndRetriesWithTheNewNameOnce(t *testing.T) {
	t.Parallel()
	refuse := func(w http.ResponseWriter) {
		http.Error(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead."}}`, http.StatusBadRequest)
	}
	k, cfg, sent := bodies(t, refuse, fine)
	ans, err := k.Ask(context.Background(), cfg, "s", "u")
	if err != nil || ans.Text != "fine" {
		t.Fatalf("Ask = %+v, %v", ans, err)
	}
	got := sent()
	if len(got) != 2 {
		t.Fatalf("%d calls, want 2", len(got))
	}
	if _, ok := got[0]["max_tokens"]; !ok || got[0]["max_completion_tokens"] != nil {
		t.Fatalf("first call: %v", got[0])
	}
	if _, ok := got[1]["max_completion_tokens"]; !ok || got[1]["max_tokens"] != nil {
		t.Fatalf("second call: %v", got[1])
	}
}

func TestOtherAsksOnlyOnceMoreAndOnlyForThatRefusal(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"still refused":    `{"error":"max_tokens is not supported, use max_completion_tokens"}`,
		"another refusal":  `{"error":"the model does not exist"}`,
		"mentions only it": `{"error":"max_tokens must be positive"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, cfg, sent := bodies(t, func(w http.ResponseWriter) { http.Error(w, body, http.StatusBadRequest) })
			if _, err := k.Ask(context.Background(), cfg, "s", "u"); err == nil {
				t.Fatal("a refusal wasn't an error")
			}
			want := 1
			if name == "still refused" {
				want = 2
			}
			if n := len(sent()); n != want {
				t.Fatalf("%d calls, want %d", n, want)
			}
		})
	}
}

func TestACompletionTokensAdapterNeverSendsMaxTokens(t *testing.T) {
	t.Parallel()
	k, cfg, sent := bodies(t, fine)
	k.Flavor.CompletionTokens = true
	if err := k.Test(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	got := sent()
	if len(got) != 1 || got[0]["max_tokens"] != nil || got[0]["max_completion_tokens"] == nil {
		t.Fatalf("sent %v", got)
	}
}
