package gatewayconfig

import (
	"slices"
	"strings"
	"testing"

	"github.com/omniswitch-dev/omniswitch/internal/router"
)

const liteLLMProxyFixture = `model_list:
  - model_name: chat
    litellm_params:
      model: openai/chat-model
      api_base: https://first.test/v1
      api_key: os.environ/FIRST_KEY
  - model_name: local
    litellm_params:
      model: openai/org/local-model
      api_base: http://127.0.0.1:4000/v1
  - model_name: backup
    litellm_params:
      model: openai/backup-model
      api_base: https://backup.test/v1
      api_key: os.environ/BACKUP_KEY
router_settings:
  fallbacks:
    - chat: [backup, local]
general_settings:
  master_key: os.environ/PROXY_KEY
`

func TestImportLiteLLM(t *testing.T) {
	output, err := ImportLiteLLM([]byte(liteLLMProxyFixture))
	if err != nil {
		t.Fatal(err)
	}
	config, err := Parse(output, ".yaml")
	if err != nil {
		t.Fatalf("generated config failed normal parsing: %v", err)
	}
	if config.Gateway.Auth == nil || !*config.Gateway.Auth || config.Gateway.Listen != "127.0.0.1:8080" ||
		config.Gateway.CacheThreshold == nil || *config.Gateway.CacheThreshold != 0 {
		t.Fatalf("unexpected generated gateway defaults: %+v", config.Gateway)
	}
	if len(config.Providers) != 3 || config.Providers[0].APIKeyEnv != "FIRST_KEY" || config.Providers[1].APIKeyEnv != "" ||
		config.Providers[2].APIKeyEnv != "BACKUP_KEY" || config.Providers[0].BaseURL != "https://first.test/v1" {
		t.Fatalf("unexpected generated providers: %+v", config.Providers)
	}
	chat := config.Routes["chat"]
	if chat.Strategy != router.StrategyFallback || len(chat.Variants) != 1 || chat.Variants[0].Model != "chat-model" {
		t.Fatalf("unexpected chat route: %+v", chat)
	}
	want := []router.FallbackTarget{{Provider: config.Providers[2].Name, Model: "backup-model"}, {Provider: config.Providers[1].Name, Model: "org/local-model"}}
	if !slices.Equal(chat.FallbackTargets, want) {
		t.Fatalf("fallback order = %+v; want %+v", chat.FallbackTargets, want)
	}
	if strings.Contains(string(output), "PROXY_KEY") || strings.Contains(string(output), "os.environ/") {
		t.Fatalf("source auth or env syntax copied to output: %s", output)
	}
}

func TestImportLiteLLMRejectsAmbiguousRoutesAndCredentials(t *testing.T) {
	const secret = "private-test-marker"
	for _, tc := range []struct {
		name, from, to, want string
	}{
		{"duplicate alias", "model_name: backup", "model_name: chat", "one deployment per alias"},
		{"unsupported model", "openai/chat-model", "azure/chat-model", "model must be openai/"},
		{"unknown fallback", "[backup, local]", "[backup, missing]", "known, distinct alias"},
		{"duplicate fallback", "[backup, local]", "[backup, backup]", "known, distinct alias"},
		{"self fallback", "[backup, local]", "[chat]", "known, distinct alias"},
		{"chained fallback", "- chat: [backup, local]", "- chat: [backup]\n    - backup: [local]", "flatten fallback chains"},
		{"unsupported route setting", "  fallbacks:", "  default_fallbacks:", "router_settings.fallbacks"},
		{"literal upstream key", "os.environ/FIRST_KEY", secret, "litellm_params.api_key must use os.environ/"},
		{"literal master key", "os.environ/PROXY_KEY", secret, "general_settings.master_key must use os.environ/"},
		{"credential in URL", "https://first.test/v1", "https://user:" + secret + "@first.test/v1", "URL without credentials"},
		{"query in URL", "https://first.test/v1", "https://first.test/v1?key=" + secret, "URL without credentials"},
		{"malformed credential", "os.environ/FIRST_KEY", "[" + secret + "]", "check field names and value types"},
		{"extra document", "os.environ/PROXY_KEY\n", "os.environ/PROXY_KEY\n---\n" + secret + "\n", "exactly one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(liteLLMProxyFixture, tc.from, tc.to, 1)
			output, err := ImportLiteLLM([]byte(input))
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(output) != 0 || strings.Contains(err.Error(), secret) {
				t.Fatalf("ImportLiteLLM returned %q / %v; want sanitized failure containing %q", output, err, tc.want)
			}
		})
	}
}
