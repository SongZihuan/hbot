package llm

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/SongZihuan/hbot/contract"
)

// Config configures the built-in LLM communication adapter.
type Config struct {
	Provider     string
	Model        string
	BaseURL      string
	WireMode     string
	MaxTokens    int
	AuthInjector contract.HTTPAuthInjector
	HTTPClient   *http.Client
}

// NewModel creates a provider-specific contract.Model implementation.
func NewModel(cfg Config) (contract.Model, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "openai":
		return NewOpenAI(cfg)
	case "anthropic":
		return NewAnthropic(cfg)
	default:
		return nil, fmt.Errorf("%w: llm provider %q (supported: openai, anthropic)", contract.ErrUnsupported, cfg.Provider)
	}
}

func cloneHTTPClient(src *http.Client, inj contract.HTTPAuthInjector) *http.Client {
	var hc http.Client
	if src != nil {
		hc = *src
	}
	if inj != nil {
		base := hc.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		hc.Transport = inj.RoundTripper(base)
	}
	return &hc
}
