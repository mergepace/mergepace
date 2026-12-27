package openai

import (
	"encoding/json"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/modeltest"
)

func TestConformance(t *testing.T) {
	modeltest.Run(t, modeltest.Adapter{
		New:         func(c *integration.Client) model.Model { return New(c) },
		Config:      func(url, key string) model.Config { return model.Config{URL: url + "/v1", Model: "a-model", Key: key} },
		TokensField: "max_completion_tokens",
		Reply: func(text string, in, out int) string {
			b, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}}},
				"usage":   map[string]int{"prompt_tokens": in, "completion_tokens": out},
			})
			return string(b)
		},
	})
}

// Registered by name, with its own address, so a model and a key are all a
// workspace gives.
func TestRegisteredWithItsOwnAddress(t *testing.T) {
	t.Parallel()
	m, ok := model.Registry.Lookup(Name)
	if !ok || m.Spec().Area != integration.AreaModel || m.Spec().Title != "OpenAI" {
		t.Fatal("not registered by name in the model area")
	}
	if err := m.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	for _, o := range m.Spec().Options {
		if o.Key == "url" && o.Default != DefaultURL {
			t.Fatalf("address default = %q", o.Default)
		}
	}
	if err := model.Check(model.Config{Model: "m", Key: "k"}, DefaultURL); err != nil {
		t.Fatalf("a model and a key aren't enough: %v", err)
	}
}
