package llm

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/SongZihuan/hbot/botcore/internal/core"
)

// Config 配置内置模型通信适配器。
type Config struct {
	// Provider 选择 openai 或 anthropic。
	Provider string
	// Model 是提供方模型名；必填。
	Model string
	// BaseURL 可选，覆盖默认 API 地址。
	BaseURL string
	// WireMode 仅对 openai 有效。
	WireMode string
	// MaxTokens 限制单次生成 Token。
	MaxTokens int
	// AuthInjector 可选，在传输边界注入凭据。
	AuthInjector core.HTTPAuthInjector
	// HTTPClient 可选，自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// NewModel 按 [Config.Provider] 创建对应的 [core.Model] 实现。
//
// 支持 openai 与 anthropic；其他提供方返回 [core.ErrUnsupported]。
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

// cloneHTTPClient 复制 HTTP 客户端并在需要时挂上凭据注入 RoundTripper。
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
