// Package openaicompat is the model adapter for any service that answers
// the widely used chat-completions API: one POST to <address>/chat/completions
// with a bearer key. Many hosted providers and local model servers speak
// it, so the address is always given.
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
// nil (production sets one with Health).
type Kind struct {
	Client *integration.Client
}

func init() { model.Registry.Register(&Kind{}) }

// Name is Name.
func (k *Kind) Name() string { return Name }

// Spec describes the adapter.
func (k *Kind) Spec() integration.Spec {
	return integration.Spec{
		Name:    Name,
		Title:   "Chat-completions model",
		Tagline: "Any provider or local server with a chat-completions API",
		Area:    integration.AreaModel,
		Docs:    "docs/guide/reference/model-connections.md",
		Options: []integration.Option{
			{Key: "url", Label: "API address", Help: "Your provider's API address, ending before /chat/completions, e.g. https://api.example.com/v1", Kind: integration.OptionURL, Validate: integration.CheckPublicURL},
			{Key: "model", Label: "Model", Help: "The model's name as your provider writes it", Kind: integration.OptionText},
		},
		Secrets: []integration.SecretSpec{{Key: "key", Label: "API key", Help: "From your provider's API keys page"}},
	}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// request sets no temperature: newer models refuse any request that does.
type request struct {
	Model     string    `json:"model"`
	Messages  []message `json:"messages"`
	MaxTokens int       `json:"max_tokens"`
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
	if err := model.Check(cfg, ""); err != nil {
		return model.Answer{}, err
	}
	if err := model.HTTPSOnly(cfg.URL); err != nil {
		return model.Answer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, model.Timeout)
	defer cancel()
	in := request{Model: cfg.Model, MaxTokens: maxTokens + model.ThinkingRoom}
	if system != "" {
		in.Messages = append(in.Messages, message{Role: "system", Content: system})
	}
	in.Messages = append(in.Messages, message{Role: "user", Content: user})
	h := http.Header{}
	h.Set("Authorization", "Bearer "+cfg.Key)
	var out reply
	// A question changes nothing on the other side: it may be sent again
	// after a rate limit or an outage.
	if _, err := k.client().JSON(ctx, integration.Request{Method: http.MethodPost, URL: model.Endpoint(cfg, "", "chat/completions"), Header: h, Idempotent: true}, in, &out); err != nil {
		return model.Answer{}, err
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return model.Answer{}, model.EmptyAnswer(k.Spec().Title)
	}
	return model.Answer{Text: model.Cut(out.Choices[0].Message.Content), Usage: model.Usage{In: out.Usage.Prompt, Out: out.Usage.Completion}}, nil
}

func (k *Kind) client() *integration.Client {
	if k.Client != nil {
		return k.Client
	}
	return model.NewClient(Name, k.Spec().Title)
}
