package ai

import (
	"testing"

	"aktenfuchs/internal/config"
)

// The operator writes the model as the price list does, not as the setting.
func TestPricesInAnotherSpelling(t *testing.T) {
	for _, key := range []string{"zai-org/GLM-5.3", "zai-org/glm-5.3", "z-ai/glm-5.3 "} {
		s := &service{cfg: &config.Config{AIPrices: map[string]config.AIPrice{key: {In: 10}}}}
		if cost, _, known := s.price(hetzner, "zai-org/GLM-5.3", "chat", tokens{in: 1_000_000}); cost != 10e9 || !known {
			t.Errorf("%q: %s", key, decimal(cost))
		}
		if _, _, known := s.price(other, "zai-org/GLM-5.3", "chat", tokens{in: 1}); !known {
			t.Errorf("%q does not count for an own account", key)
		}
	}
}
