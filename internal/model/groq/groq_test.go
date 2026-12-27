package groq

import (
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/modeltest"
)

func TestAdapter(t *testing.T) {
	modeltest.RunNamedChatCompletions(t, func(c *integration.Client) model.Model { return New(c) }, "", Name, "Groq", DefaultURL)
}
