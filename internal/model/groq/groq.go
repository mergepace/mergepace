// Package groq is the model adapter for Groq's API by name: the shared
// chat-completions call (openaicompat) with Groq's address filled in.
package groq

import (
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/openaicompat"
)

// Name is the adapter's registered name.
const Name = "groq"

// DefaultURL is the API's address when none is given.
const DefaultURL = "https://api.groq.com/openai/v1"

// Kind is the adapter. Client makes every call; a zero Client is used when
// nil (production sets one with Health).
type Kind struct{ openaicompat.Kind }

// New is the adapter calling through c (nil: its own client).
func New(c *integration.Client) *Kind {
	return &Kind{openaicompat.Kind{Client: c, Flavor: openaicompat.Flavor{
		Name: Name, Title: "Groq", Tagline: "Open models through Groq's API", DefaultURL: DefaultURL, Rank: 3,
		KeyHelp: "From the API keys page of your Groq console",
	}}}
}

func init() { model.Registry.Register(New(nil)) }
