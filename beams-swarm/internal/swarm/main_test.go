package swarm

import (
	"os"
	"testing"
)

// Code under test reads the model endpoint and token from the environment. A
// developer shell or Beam exports real ones, so clear them: tests never call a model.
func TestMain(m *testing.M) {
	for _, key := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", "OPENAI_BASE_URL", "OPENAI_API_KEY"} {
		os.Unsetenv(key)
	}
	m.Run()
}
