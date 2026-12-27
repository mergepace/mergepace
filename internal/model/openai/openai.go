// Package openai is the model adapter for OpenAI's API by name. It is the
// shared chat-completions call (openaicompat) with OpenAI's address filled
// in and the newer token limit, max_completion_tokens, which OpenAI's
// reasoning models need and refuse max_tokens for.
package openai

import (
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/openaicompat"
)

// Name is the adapter's registered name.
const Name = "openai"

// DefaultURL is the API's address when none is given.
const DefaultURL = "https://api.openai.com/v1"

// Kind is the adapter. Client makes every call; a zero Client is used when
// nil (production sets one with Health).
type Kind struct{ openaicompat.Kind }

// New is the adapter calling through c (nil: its own client).
func New(c *integration.Client) *Kind {
	return &Kind{openaicompat.Kind{Client: c, Flavor: openaicompat.Flavor{
		Name: Name, Title: "OpenAI", Tagline: "GPT models through OpenAI's API", DefaultURL: DefaultURL, Rank: 2,
		CompletionTokens: true, KeyHelp: "From the API keys page of your OpenAI account",
	}}}
}

func init() { model.Registry.Register(New(nil)) }
