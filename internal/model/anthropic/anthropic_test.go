package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/modeltest"
)

func TestConformance(t *testing.T) {
	modeltest.Run(t, modeltest.Adapter{
		New:    func(c *integration.Client) model.Model { return &Kind{Client: c} },
		Config: func(url, key string) model.Config { return model.Config{URL: url, Model: "a-model", Key: key} },
		Reply: func(text string, in, out int) string {
			b, _ := json.Marshal(map[string]any{
				"content": []any{map[string]string{"type": "text", "text": text}},
				"usage":   map[string]int{"input_tokens": in, "output_tokens": out},
			})
			return string(b)
		},
	})
}

func TestRegisteredWithADefaultAddress(t *testing.T) {
	t.Parallel()
	if m, ok := model.Registry.Lookup(Name); !ok || m.Spec().Area != integration.AreaModel {
		t.Fatal("not registered in the model area")
	}
	if err := (&Kind{}).Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if err := model.Check(model.Config{Model: "m", Key: "k"}, DefaultURL); err != nil {
		t.Fatalf("no address with a default: %v", err)
	}
	if got := model.Endpoint(model.Config{}, DefaultURL, "v1/messages"); got != DefaultURL+"/v1/messages" {
		t.Fatalf("Endpoint = %s", got)
	}
}

// Newer models refuse any request that sets temperature, and think before
// they answer, which counts toward max_tokens: neither may stop an answer.
func TestRequestNewerModelsAccept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		call func(k *Kind, cfg model.Config) error
		text int
	}{
		"ask": {func(k *Kind, cfg model.Config) error {
			_, err := k.Ask(context.Background(), cfg, "s", "u")
			return err
		}, model.MaxOutputTokens},
		"test": {func(k *Kind, cfg model.Config) error { return k.Test(context.Background(), cfg) }, model.TestOutputTokens},
	} {
		t.Run(name, func(t *testing.T) {
			f := integrationtest.Start(t, (&Kind{}).Spec())
			bodies := make(chan []byte, 1)
			f.Serve(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies <- b
				// A thinking block comes first and is no part of the answer.
				io.WriteString(w, `{"content":[{"type":"thinking","thinking":""},{"type":"text","text":"fine"}]}`)
			})
			if err := tc.call(&Kind{Client: f.Client}, model.Config{URL: f.URL, Model: "a-model", Key: f.Secret}); err != nil {
				t.Fatal(err)
			}
			var sent map[string]any
			if err := json.Unmarshal(<-bodies, &sent); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"temperature", "top_p", "top_k"} {
				if v, ok := sent[field]; ok {
					t.Errorf("the request sets %s to %v", field, v)
				}
			}
			if got, want := sent["max_tokens"], float64(tc.text+thinkingRoom); got != want {
				t.Errorf("max_tokens = %v, want %v", got, want)
			}
		})
	}
}
