package llm

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/SongZihuan/hbot/botcore/internal/core"
)

// Config 配置内置模型通信适配器。
type Config struct {
	Provider     string
	Model        string
	BaseURL      string
	WireMode     string
	MaxTokens    int
	AuthInjector core.HTTPAuthInjector
	HTTPClient   *http.Client
}

// NewModel 按提供方创建对应的 core.Model 实现。
func NewModel(cfg Config) (core.Model, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "openai":
		return NewOpenAI(cfg)
	case "anthropic":
		return NewAnthropic(cfg)
	default:
		return nil, fmt.Errorf("%w: llm provider %q (supported: openai, anthropic)", core.ErrUnsupported, cfg.Provider)
	}
}

func cloneHTTPClient(src *http.Client, inj core.HTTPAuthInjector) *http.Client {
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
