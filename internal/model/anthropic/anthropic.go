// Package anthropic is the model adapter for Anthropic's messages API:
// one POST to <address>/v1/messages with the key in x-api-key.
package anthropic

import (
	"context"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
)

// Name is the adapter's registered name.
const Name = "anthropic"

// DefaultURL is the API's address when none is given.
const DefaultURL = "https://api.anthropic.com"

// apiVersion is the messages API version this adapter speaks.
const apiVersion = "2023-06-01"

// thinkingRoom is added to max_tokens: newer models think before they
// answer, some can't be told not to, and thinking counts toward the limit,
// so a limit sized for the answer alone can end before any text. It is a
// ceiling, not a spend: only the tokens used are billed.
const thinkingRoom = 4000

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
		Title:   "Anthropic",
		Tagline: "Claude models through Anthropic's API",
		Area:    integration.AreaModel,
		Docs:    "docs/guide/reference/model-connections.md",
		Options: []integration.Option{
			{Key: "model", Label: "Model", Help: "The model's name as Anthropic's docs write it", Kind: integration.OptionText},
			{Key: "url", Label: "API address", Help: "Change it only if your account uses another address", Kind: integration.OptionURL, Default: DefaultURL, Validate: integration.CheckPublicURL},
		},
		Secrets: []integration.SecretSpec{{Key: "key", Label: "API key", Help: "From the API keys page of your Anthropic console"}},
	}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// request sets no temperature, top_p or top_k: newer models refuse them.
type request struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system,omitempty"`
	Messages  []message `json:"messages"`
}

type reply struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage struct {
		In  int `json:"input_tokens"`
		Out int `json:"output_tokens"`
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
	if err := model.Check(cfg, DefaultURL); err != nil {
		return model.Answer{}, err
	}
	if err := model.HTTPSOnly(cfg.URL); err != nil {
		return model.Answer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, model.Timeout)
	defer cancel()
	in := request{Model: cfg.Model, MaxTokens: maxTokens + thinkingRoom, System: system, Messages: []message{{Role: "user", Content: user}}}
	h := http.Header{}
	h.Set("x-api-key", cfg.Key)
	h.Set("anthropic-version", apiVersion)
	var out reply
	// A question changes nothing on the other side: it may be sent again
	// after a rate limit or an outage.
	if _, err := k.client().JSON(ctx, integration.Request{Method: http.MethodPost, URL: model.Endpoint(cfg, DefaultURL, "v1/messages"), Header: h, Idempotent: true}, in, &out); err != nil {
		return model.Answer{}, err
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	if strings.TrimSpace(b.String()) == "" {
		return model.Answer{}, model.EmptyAnswer(k.Spec().Title)
	}
	return model.Answer{Text: model.Cut(b.String()), Usage: model.Usage{In: out.Usage.In, Out: out.Usage.Out}}, nil
}

func (k *Kind) client() *integration.Client {
	if k.Client != nil {
		return k.Client
	}
	return &integration.Client{Name: Name, Title: k.Spec().Title}
}
