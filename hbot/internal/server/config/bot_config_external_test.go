package config_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestParseBotYAMLRejectsInvalidScalarTypes(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "quoted integer",
			yaml: "id: demo\nmax_tokens: \"4096\"\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "float integer with zero fraction",
			yaml: "id: demo\nmax_tokens: 4096.0\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "float integer with fraction",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  max_tokens: 100.5\n",
		},
		{
			name: "int in header value",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: h\n    kind: http\n    url: http://127.0.0.1:9000\n    headers:\n      X-Num: 123\n",
		},
		{
			name: "bool in env value",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    env:\n      DEBUG: true\n",
		},
		{
			name: "null in env value",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    env:\n      EMPTY: null\n",
		},
		{
			name: "int in args",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    args:\n      - 42\n",
		},
		{
			name: "bool in system_prompt",
			yaml: "id: demo\nsystem_prompt: true\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.yaml), "demo"); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestParseBotYAMLRejectsPlaintextCredentialsAndMismatchedEndpointFields(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "plaintext llm.api_key",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: sk-plain\n",
		},
		{
			name: "mixed llm.api_key",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: \"Bearer ${secret.openai_key}\"\n",
		},
		{
			name: "plaintext telegram.token",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\ntelegram:\n  enabled: true\n  token: 123:plain\n",
		},
		{
			name: "plaintext irc.token",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nirc:\n  enabled: true\n  addr: 127.0.0.1:6667\n  nick: hbot\n  token: plain-pass\n",
		},
		{
			name: "env on http endpoint",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: h\n    kind: http\n    url: http://127.0.0.1:9000\n    env:\n      FOO: bar\n",
		},
		{
			name: "headers on stdio endpoint",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    headers:\n      X-A: b\n",
		},
		{
			name: "empty env key",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    env:\n      \"\": val\n",
		},
		{
			name: "env key contains equals",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    env:\n      \"A=B\": val\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.yaml), "demo"); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestParseBotYAMLRejectsUnknownAndRemovedFields(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "unknown max_steps",
			yaml: "id: demo\nmax_steps: 32\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "removed llm.secret_scope",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  secret_scope: llm\n",
		},
		{
			name: "removed telegram.secret_scope",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\ntelegram:\n  enabled: false\n  secret_scope: tg\n",
		},
		{
			name: "removed irc.secret_scope",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nirc:\n  enabled: false\n  secret_scope: irc\n",
		},
		{
			name: "removed endpoint.secret_scope",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: mcp\n    kind: http\n    url: http://127.0.0.1:9000\n    secret_scope: mcp\n",
		},
		{
			name: "removed endpoint.auth_header",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: mcp\n    kind: http\n    url: http://127.0.0.1:9000\n    auth_header: X-Api-Key\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.yaml), "demo"); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestParseBotYAMLRejectsSecretRefsInDisallowedFieldsAndBadSyntax(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "system_prompt",
			yaml: "id: demo\nsystem_prompt: \"use ${secret.openai}\"\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "endpoint url",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: h\n    kind: http\n    url: http://example.com/${secret.tok}\n",
		},
		{
			name: "endpoint command",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: ${secret.cmd}\n",
		},
		{
			name: "endpoint args",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    args:\n      - ${secret.tok}\n",
		},
		{
			name: "header key",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: h\n    kind: http\n    url: http://127.0.0.1:9000\n    headers:\n      \"${secret.hdr}\": val\n",
		},
		{
			name: "env key",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: echo\n    env:\n      \"${secret.key}\": val\n",
		},
		{
			name: "unclosed ref",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai\n",
		},
		{
			name: "empty ref name",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.}\n",
		},
		{
			name: "whitespace ref name",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.bad name}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.yaml), "demo"); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestExtractSecretRefsAndPreservesDottedKeys(t *testing.T) {
	raw := `id: demo
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
telegram:
  enabled: true
  token: ${secret.tg_token}
irc:
  enabled: true
  addr: 127.0.0.1:6667
  nick: hbot
  token: ${secret.irc_pass}
endpoints:
  - id: remote
    kind: http
    url: http://127.0.0.1:9000/mcp
    headers:
      Authorization: "Bearer ${secret.mcp_http}"
      X.Custom.Header: ${secret.openai_key}
  - id: local
    kind: stdio
    command: my-mcp
    env:
      API_TOKEN: ${secret.mcp_stdio}
`
	bc, err := config.ParseBotYAML([]byte(raw), "demo")
	if err != nil {
		t.Fatalf("ParseBotYAML: %v", err)
	}
	if got := bc.Endpoints[0].Headers["X.Custom.Header"]; got != "${secret.openai_key}" {
		t.Fatalf("expected dotted header key preserved, got %q (headers=%v)", got, bc.Endpoints[0].Headers)
	}
	refs, err := config.ExtractSecretRefs(bc)
	if err != nil {
		t.Fatalf("ExtractSecretRefs: %v", err)
	}
	want := []string{"irc_pass", "mcp_http", "mcp_stdio", "openai_key", "tg_token"}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("refs=%v, want %v", refs, want)
	}
}

func TestResolveSecretTemplateSinglePass(t *testing.T) {
	secrets := map[string]string{
		"a": "${secret.b}",
		"b": "should-not-expand",
	}
	got, err := config.ResolveSecretTemplate("Bearer ${secret.a}", func(name string) (string, error) {
		return secrets[name], nil
	})
	if err != nil {
		t.Fatalf("ResolveSecretTemplate: %v", err)
	}
	if got != "Bearer ${secret.b}" {
		t.Fatalf("expected single-pass expansion, got %q", got)
	}
}

func TestParseBotYAMLIRCRequiresAddrAndNick(t *testing.T) {
	missingAddr := `id: demo
llm:
  provider: openai
  model: gpt-4o-mini
irc:
  enabled: true
  nick: hbot
`
	if _, err := config.ParseBotYAML([]byte(missingAddr), "demo"); err == nil || !strings.Contains(err.Error(), "irc.addr") {
		t.Fatalf("expected irc.addr error, got %v", err)
	}
}

func TestValidateBotID(t *testing.T) {
	valid := []string{"a", "0", "alpha", "bot_01-x", strings.Repeat("a", 64)}
	for _, id := range valid {
		if err := config.ValidateBotID(id); err != nil {
			t.Fatalf("expected valid bot id %q, got %v", id, err)
		}
	}
	invalid := []string{
		"", ".", "..", "a.b", "a..b", "a/b", `a\b`, "../config",
		"Alpha", "-a", "_a", " a", "a ", "a b", "a\n", strings.Repeat("a", 65),
	}
	for _, id := range invalid {
		if err := config.ValidateBotID(id); err == nil {
			t.Fatalf("expected invalid bot id %q to be rejected", id)
		}
	}
}

func TestParseBotYAMLOptionalNullsAndRequiredNulls(t *testing.T) {
	optionalNulls := `id: demo
system_prompt:
poll_interval: null
max_tokens: ~
timeline_limit:
compact_threshold: null
event_log_disabled:
event_log_retain_days: null
llm:
  provider: openai
  model: gpt-4o-mini
  base_url:
  wire_mode: null
  max_tokens: ~
  api_key:
telegram:
  enabled:
  api_base_url: null
  token:
irc:
  enabled: false
  addr:
  nick: null
  tls:
  token: ~
`
	bc, err := config.ParseBotYAML([]byte(optionalNulls), "demo")
	if err != nil {
		t.Fatalf("expected optional YAML nulls to be accepted as unset, got %v", err)
	}
	if bc.SystemPrompt != "" || bc.MaxTokens != 0 || bc.PollInterval != "" || bc.LLM.APIKey != "" || bc.EventLogDisabled {
		t.Fatalf("expected zero values for optional null fields, got %+v", bc)
	}

	requiredNulls := []struct {
		name string
		yaml string
	}{
		{
			name: "null id with expectID",
			yaml: "id:\nllm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "null llm",
			yaml: "id: demo\nllm:\n",
		},
		{
			name: "null llm.provider",
			yaml: "id: demo\nllm:\n  provider:\n  model: gpt-4o-mini\n",
		},
		{
			name: "null llm.model",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: null\n",
		},
		{
			name: "null endpoint id",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id:\n    kind: http\n    url: http://127.0.0.1:9000\n",
		},
		{
			name: "null endpoint url",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: h\n    kind: http\n    url:\n",
		},
		{
			name: "null endpoint command",
			yaml: "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\nendpoints:\n  - id: s\n    kind: stdio\n    command: null\n",
		},
	}
	for _, tc := range requiredNulls {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.yaml), "demo"); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}
