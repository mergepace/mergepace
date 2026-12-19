package openaicompat

import (
	"encoding/json"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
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
