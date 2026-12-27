// Package openaicompat is the model adapter for any service that answers
// the widely used chat-completions API: one POST to <address>/chat/completions
// with a bearer key. Many hosted providers and local model servers speak
// it, so the address is given, unless a thin adapter (Flavor) fills it in.
package openaicompat

import (
	"context"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
)

// Name is the adapter's registered name.
const Name = "openai_compatible"

// Kind is the adapter. Client makes every call; a zero Client is used when
// nil (production sets one with Health). A zero Flavor is the generic
// "any service" adapter; a thin adapter for one named service (openai,
// groq) sets Flavor and registers itself under its own name.
type Kind struct {
	Client *integration.Client
	Flavor Flavor
}

// Flavor says how a named service differs from the generic adapter. The
// call itself is shared, so a vendor adapter is only this.
type Flavor struct {
	// Name, Title and Tagline replace the generic adapter's own; Name ""
	// means the generic adapter.
	Name, Title, Tagline string
	// DefaultURL is the service's address; "" means the address is asked.
	DefaultURL string
	// CompletionTokens: send max_completion_tokens (newer models refuse
	// max_tokens). false sends max_tokens, and asks once more with
	// max_completion_tokens when the service says it knows only that.
	CompletionTokens bool
	// Rank is the place in the provider list (see model.Ranked); 0: after
	// the ranked ones.
	Rank int
	// KeyHelp is the words for the key field, when the service has its own.
	KeyHelp string
}

func init() { model.Registry.Register(&Kind{}) }

// Name is the adapter's registered name.
func (k *Kind) Name() string {
	if k.Flavor.Name != "" {
		return k.Flavor.Name
	}
	return Name
}

// Rank is Flavor.Rank, or last for the generic adapter (model.Ranked).
func (k *Kind) Rank() int {
	if k.Flavor.Rank > 0 {
		return k.Flavor.Rank
	}
	return 1 << 30
}

// Spec describes the adapter.
func (k *Kind) Spec() integration.Spec {
	f := k.Flavor
	if f.Name == "" {
		f = Flavor{Title: "Other (chat-completions API)", Tagline: "Any provider or local server with a chat-completions API",
			KeyHelp: "From your provider's API keys page"}
	}
	url := integration.Option{Key: "url", Label: "API address", Kind: integration.OptionURL, Validate: integration.CheckPublicURL, Default: f.DefaultURL,
		Help: "Your provider's API address, ending before /chat/completions, e.g. https://api.example.com/v1"}
	if f.DefaultURL != "" {
		url.Help = "Change it only if your account uses another address"
	}
	return integration.Spec{
		Name:    k.Name(),
		Title:   f.Title,
		Tagline: f.Tagline,
		Area:    integration.AreaModel,
		Docs:    "docs/guide/reference/model-connections.md",
		Options: []integration.Option{url,
			{Key: "model", Label: "Model", Help: "The model's name as your provider writes it", Kind: integration.OptionText},
		},
		Secrets: []integration.SecretSpec{{Key: "key", Label: "API key", Help: f.KeyHelp}},
	}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// request sets no temperature: newer models refuse any request that does.
// Exactly one of the two limits is sent.
type request struct {
	Model               string    `json:"model"`
	Messages            []message `json:"messages"`
	MaxTokens           int       `json:"max_tokens,omitempty"`
	MaxCompletionTokens int       `json:"max_completion_tokens,omitempty"`
}

type reply struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

// Ask sends one question.
func (k *Kind) Ask(ctx context.Context, cfg model.Config, system, user string) (model.Answer, error) {
	return k.ask(ctx, cfg, system, user, model.MaxOutputTokens)
}

// Test asks the test question.
func (k *Kind) Test(ctx context.Context, cfg model.Config) error {
	_, err := k.ask(ctx, cfg, "", model.TestQuestion, model.TestOutputTokens)
	return err
}

func (k *Kind) ask(ctx context.Context, cfg model.Config, system, user string, maxTokens int) (model.Answer, error) {
	def := k.Flavor.DefaultURL
	if err := model.Check(cfg, def); err != nil {
		return model.Answer{}, err
	}
	if err := model.HTTPSOnly(cfg.URL); err != nil {
		return model.Answer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, model.Timeout)
	defer cancel()
	in := request{Model: cfg.Model}
	if system != "" {
		in.Messages = append(in.Messages, message{Role: "system", Content: system})
	}
	in.Messages = append(in.Messages, message{Role: "user", Content: user})
	limit := maxTokens + model.ThinkingRoom
	if k.Flavor.CompletionTokens {
		in.MaxCompletionTokens = limit
	} else {
		in.MaxTokens = limit
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+cfg.Key)
	var out reply
	// A question changes nothing on the other side: it may be sent again
	// after a rate limit or an outage.
	req := integration.Request{Method: http.MethodPost, URL: model.Endpoint(cfg, def, "chat/completions"), Header: h, Idempotent: true}
	resp, err := k.client().JSON(ctx, req, in, &out)
	if err != nil && !k.Flavor.CompletionTokens && refusesMaxTokens(resp) {
		// The service knows only the newer name: ask once more with it.
		in.MaxTokens, in.MaxCompletionTokens = 0, limit
		out = reply{}
		_, err = k.client().JSON(ctx, req, in, &out)
	}
	if err != nil {
		return model.Answer{}, err
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return model.Answer{}, model.EmptyAnswer(k.Spec().Title)
	}
	return model.Answer{Text: model.Cut(out.Choices[0].Message.Content), Usage: model.Usage{In: out.Usage.Prompt, Out: out.Usage.Completion}}, nil
}

// refusesMaxTokens reports whether resp is a 400 that names max_tokens as
// unsupported (the service's words are only read here, never kept).
func refusesMaxTokens(resp *integration.Response) bool {
	if resp == nil || resp.Status != http.StatusBadRequest {
		return false
	}
	body := strings.ToLower(string(resp.Body))
	return strings.Contains(body, "max_tokens") && strings.Contains(body, "max_completion_tokens")
}

func (k *Kind) client() *integration.Client {
	if k.Client != nil {
		return k.Client
	}
	return model.NewClient(k.Name(), k.Spec().Title)
}
