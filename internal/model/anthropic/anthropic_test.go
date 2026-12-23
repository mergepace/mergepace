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

// A thinking block comes first and is no part of the answer.
func TestThinkingBlockIsNotTheAnswer(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&Kind{}).Spec())
	f.Serve(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"content":[{"type":"thinking","thinking":""},{"type":"text","text":"fine"}]}`)
	})
	ans, err := (&Kind{Client: f.Client}).Ask(context.Background(), model.Config{URL: f.URL, Model: "a-model", Key: f.Secret}, "s", "u")
	if err != nil || ans.Text != "fine" {
		t.Fatalf("Ask = %+v, %v", ans, err)
	}
}
