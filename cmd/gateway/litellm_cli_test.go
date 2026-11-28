package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omniswitch-dev/omniswitch/internal/gatewayconfig"
)

func TestDispatchImportLiteLLM(t *testing.T) {
	var stdout, stderr bytes.Buffer
	action, code := dispatch([]string{"import-litellm"}, &stdout, &stderr, nil)
	if action != actionExit || code != 2 || stdout.Len() != 0 {
		t.Fatalf("missing path: action=%v code=%d stdout=%q", action, code, stdout.String())
	}
	stderr.Reset()
	path := filepath.Join(t.TempDir(), "litellm.yaml")
	input := []byte(`model_list:
  - model_name: app-chat
    litellm_params:
      model: openai/backend-model
      api_base: https://provider.test/v1
      api_key: os.environ/PROVIDER_API_KEY
`)
	if err := os.WriteFile(path, input, 0o600); err != nil {
		t.Fatal(err)
	}
	action, code = dispatch([]string{"import-litellm", path}, &stdout, &stderr, nil)
	if action != actionExit || code != 0 || !strings.Contains(stderr.String(), "OMNISWITCH_BOOTSTRAP_API_KEY") {
		t.Fatalf("import: action=%v code=%d stderr=%q", action, code, stderr.String())
	}
	config, err := gatewayconfig.Parse(stdout.Bytes(), ".yaml")
	if err != nil || config.Routes["app-chat"].Provider == "" {
		t.Fatalf("stdout should contain usable YAML only: %q / %v", stdout.String(), err)
	}
}
