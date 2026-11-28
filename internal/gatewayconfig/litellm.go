package gatewayconfig

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/omniswitch-dev/omniswitch/internal/router"
	"go.yaml.in/yaml/v3"
)

type liteLLMConfig struct {
	ModelList      []liteLLMDeployment `yaml:"model_list"`
	RouterSettings struct {
		Fallbacks []map[string][]string `yaml:"fallbacks"`
	} `yaml:"router_settings"`
	GeneralSettings struct {
		MasterKey string `yaml:"master_key"`
	} `yaml:"general_settings"`
}

type liteLLMDeployment struct {
	Name   string `yaml:"model_name"`
	Params struct {
		Model   string `yaml:"model"`
		APIBase string `yaml:"api_base"`
		APIKey  string `yaml:"api_key"`
	} `yaml:"litellm_params"`
}

var liteLLMEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ImportLiteLLM converts a chat routing subset of LiteLLM proxy YAML. Errors
// intentionally omit source values, including YAML decoder diagnostics that
// may contain credentials.
func ImportLiteLLM(data []byte) ([]byte, error) {
	var source liteLLMConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&source); err != nil {
		return nil, fmt.Errorf("expected LiteLLM YAML with model_list, optional router_settings.fallbacks and general_settings.master_key; check field names and value types")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("expected exactly one LiteLLM YAML document")
	}
	if len(source.ModelList) == 0 {
		return nil, fmt.Errorf("model_list must contain at least one deployment")
	}
	if _, err := liteLLMKeyEnv(source.GeneralSettings.MasterKey, "general_settings.master_key"); err != nil {
		return nil, err
	}

	auth, cacheThreshold := true, 0.0
	target := Config{
		APIVersion: APIVersion, Kind: Kind,
		Gateway: Gateway{Listen: "127.0.0.1:8080", Auth: &auth, CacheThreshold: &cacheThreshold},
		Routes:  make(map[string]router.Route, len(source.ModelList)),
	}
	for i, entry := range source.ModelList {
		field := fmt.Sprintf("model_list[%d]", i)
		if !validLiteLLMModel(entry.Name) {
			return nil, fmt.Errorf("%s.model_name must be an explicit alias without wildcards or whitespace", field)
		}
		if _, exists := target.Routes[entry.Name]; exists {
			return nil, fmt.Errorf("%s.model_name duplicates an alias; only one deployment per alias can be imported", field)
		}
		account, err := liteLLMProvider(entry, i, field+".litellm_params")
		if err != nil {
			return nil, err
		}
		target.Providers = append(target.Providers, account)
		target.Routes[entry.Name] = router.Route{
			Provider: account.Name,
			Variants: []router.Variant{{Provider: account.Name, Model: account.Models[0], Weight: 100}},
		}
	}
	if err := importLiteLLMFallbacks(target.Routes, source.RouterSettings.Fallbacks); err != nil {
		return nil, err
	}
	if err := Validate(target); err != nil {
		return nil, fmt.Errorf("could not validate the converted OmniSwitch config")
	}
	return yaml.Marshal(target)
}

func liteLLMProvider(entry liteLLMDeployment, index int, field string) (ProviderAccount, error) {
	model, ok := strings.CutPrefix(entry.Params.Model, "openai/")
	if !ok || !validLiteLLMModel(model) {
		return ProviderAccount{}, fmt.Errorf("%s.model must be openai/<explicit upstream model ID>", field)
	}
	base := entry.Params.APIBase
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.ForceQuery || parsed.RawQuery != "" || strings.ContainsAny(base, "#${}") {
		return ProviderAccount{}, fmt.Errorf("%s.api_base must be an explicit HTTP(S) URL without credentials, a query, or a fragment", field)
	}
	keyEnv, err := liteLLMKeyEnv(entry.Params.APIKey, field+".api_key")
	if err != nil {
		return ProviderAccount{}, err
	}
	return ProviderAccount{Name: fmt.Sprintf("litellm-%d", index+1), Type: "custom", BaseURL: base, APIKeyEnv: keyEnv, Models: []string{model}}, nil
}

func validLiteLLMModel(model string) bool {
	return model != "" && !strings.ContainsAny(model, "*?[]$ \t\r\n") && !strings.HasPrefix(model, "os.environ/")
}

func liteLLMKeyEnv(value, field string) (string, error) {
	if value == "" {
		return "", nil
	}
	name, ok := strings.CutPrefix(value, "os.environ/")
	if !ok || !liteLLMEnvName.MatchString(name) {
		return "", fmt.Errorf("%s must use os.environ/VARIABLE with a valid environment variable name; remove literal credentials before importing", field)
	}
	return name, nil
}

func importLiteLLMFallbacks(routes map[string]router.Route, fallbacks []map[string][]string) error {
	for i, group := range fallbacks {
		if len(group) != 1 {
			return fmt.Errorf("router_settings.fallbacks[%d] must map one explicit alias to a list of backup aliases", i)
		}
		for source, backups := range group {
			route, exists := routes[source]
			if !exists || len(backups) == 0 || len(route.FallbackTargets) != 0 {
				return fmt.Errorf("router_settings.fallbacks[%d] must define a non-empty backup list once for a known alias", i)
			}
			seen := map[string]bool{source: true}
			for j, backup := range backups {
				backupRoute, exists := routes[backup]
				if !exists || seen[backup] {
					return fmt.Errorf("router_settings.fallbacks[%d] backup %d must be a known, distinct alias", i, j)
				}
				seen[backup] = true
				route.FallbackTargets = append(route.FallbackTargets, router.FallbackTarget{
					Provider: backupRoute.Provider, Model: backupRoute.Variants[0].Model,
				})
			}
			route.Strategy = router.StrategyFallback
			routes[source] = route
		}
	}
	for i, group := range fallbacks {
		for _, backups := range group {
			for _, backup := range backups {
				if len(routes[backup].FallbackTargets) > 0 {
					return fmt.Errorf("router_settings.fallbacks[%d] uses a backup with its own fallbacks; flatten fallback chains into explicit ordered lists before importing", i)
				}
			}
		}
	}
	return nil
}
