package botruntime

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// secretTracker 在单个 Bot 实例生命周期内于内存中记录曾解析过的全部密钥明文值。
//
// 仅驻留内存、不落盘；密钥随后被轮换或删除时，历史值仍会参与运行日志脱敏。
type secretTracker struct {
	// mu 保护 seen 集合的并发读写。
	mu sync.Mutex
	// seen 保存本实例生命周期内曾解析或观察到的非空密钥值。
	seen map[string]struct{}
}

// newSecretTracker 创建空的实例级密钥值内存集合。
func newSecretTracker() *secretTracker {
	return &secretTracker{seen: make(map[string]struct{})}
}

// record 将单个非空密钥明文值记入内存集合。
func (t *secretTracker) record(val string) {
	if t == nil || strings.TrimSpace(val) == "" {
		return
	}
	t.mu.Lock()
	t.seen[val] = struct{}{}
	t.mu.Unlock()
}

// snapshot 并入当前密钥库值，并返回本实例生命周期内所有已知密钥值的去重快照。
func (t *secretTracker) snapshot(current []string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, val := range current {
		if strings.TrimSpace(val) == "" {
			continue
		}
		t.seen[val] = struct{}{}
	}
	if len(t.seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.seen))
	for val := range t.seen {
		out = append(out, val)
	}
	return out
}

// secretResolver 按 botID 在发送请求或启动子进程时解析 `${secret.名称}` 模板。
type secretResolver func(tmpl string) (string, error)

// newSecretResolver 构造绑定到指定 botID 密钥空间的模板解析函数，并把解析到的每个原始密钥值记入 tracker。
func newSecretResolver(s *secret.Service, botID string, tracker *secretTracker) secretResolver {
	return func(tmpl string) (string, error) {
		return config.ResolveSecretTemplate(tmpl, func(name string) (string, error) {
			val, err := s.Get(botID, name)
			if err != nil {
				return "", err
			}
			tracker.record(val)
			return val, nil
		})
	}
}

// missingSecrets 检查 refs 中哪些密钥名尚未在 botID 对应的密钥空间中存在。
func missingSecrets(s *secret.Service, botID string, refs []string) []string {
	var missing []string
	for _, name := range refs {
		if !s.Has(botID, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// urlOrigin 表示用于同源校验的规范化 URL 源（scheme、host 与有效端口）。
type urlOrigin struct {
	// scheme 是小写协议名（如 http 或 https）。
	scheme string
	// host 是小写主机名（不含端口）。
	host string
	// port 是显式端口或协议默认端口（http 为 80，https 为 443）。
	port string
}

// parseURLOrigin 解析 rawURL 的协议、主机与有效端口；缺少协议或主机时返回错误。
func parseURLOrigin(rawURL string) (urlOrigin, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return urlOrigin{}, fmt.Errorf("botruntime: parse origin URL %q: %w", rawURL, err)
	}
	origin, ok := originFromURL(u)
	if !ok {
		return urlOrigin{}, fmt.Errorf("botruntime: origin URL %q missing scheme or host", rawURL)
	}
	return origin, nil
}

// originFromURL 从已解析的 URL 提取规范化源；缺 scheme 或 host 时返回 false。
func originFromURL(u *url.URL) (urlOrigin, bool) {
	if u == nil {
		return urlOrigin{}, false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme == "" || host == "" {
		return urlOrigin{}, false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return urlOrigin{scheme: scheme, host: host, port: port}, true
}

// allows 判断目标请求 URL 是否与绑定源同源（含拒绝 https 到 http 降级）。
func (o urlOrigin) allows(target *url.URL) bool {
	got, ok := originFromURL(target)
	if !ok {
		return false
	}
	if o.scheme == "https" && got.scheme != "https" {
		return false
	}
	return o.scheme == got.scheme && o.host == got.host && o.port == got.port
}

// stripHeaders 删除请求中已存在的指定敏感请求头。
func stripHeaders(h http.Header, names ...string) {
	for _, name := range names {
		h.Del(name)
	}
}

// llmAuthInjector 在 LLM HTTP 请求发出前解析 `api_key` 模板并按同源约束注入鉴权头。
type llmAuthInjector struct {
	// origin 是绑定到 LLM endpoint 的允许源。
	origin urlOrigin
	// header 是目标鉴权请求头名（OpenAI 为 Authorization，Anthropic 为 X-Api-Key）。
	header string
	// prefix 是拼接在密钥值前的固定前缀（如 `Bearer `）。
	prefix string
	// tmpl 是保留 `${secret.名称}` 原文的 `llm.api_key` 字段值。
	tmpl string
	// resolve 在请求发出时读取最新密钥并完成单次替换。
	resolve secretResolver
}

// RoundTripper 包装 base 并返回直接实现 [http.RoundTripper] 的同源鉴权注入器。
func (i *llmAuthInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &llmAuthRoundTripper{
		base:    base,
		origin:  i.origin,
		header:  i.header,
		prefix:  i.prefix,
		tmpl:    i.tmpl,
		resolve: i.resolve,
	}
}

// llmAuthRoundTripper 在每次 LLM 请求发出时校验同源并注入鉴权头。
type llmAuthRoundTripper struct {
	base    http.RoundTripper
	origin  urlOrigin
	header  string
	prefix  string
	tmpl    string
	resolve secretResolver
}

// RoundTrip 仅在目标 URL 与绑定源同源时注入最新鉴权头；跨源或降级请求会删除已有敏感头。
func (rt *llmAuthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if !rt.origin.allows(req.URL) {
		stripHeaders(cloned.Header, rt.header, "Authorization", "Proxy-Authorization", "X-Api-Key")
		return rt.base.RoundTrip(cloned)
	}
	val, err := rt.resolve(rt.tmpl)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(val) == "" {
		return nil, fmt.Errorf("botruntime: resolved llm api_key is empty")
	}
	cloned.Header.Set(rt.header, rt.prefix+val)
	return rt.base.RoundTrip(cloned)
}

// headerMapInjector 在 HTTP MCP 请求发出前按同源约束解析并注入 headers。
type headerMapInjector struct {
	// origin 是绑定到 HTTP MCP endpoint URL 的允许源。
	origin urlOrigin
	// headers 保存原始请求头映射（值保留 `${secret.名称}` 原文）。
	headers map[string]string
	// resolve 在请求发出时读取最新密钥并完成单次替换。
	resolve secretResolver
}

// RoundTripper 包装 base 并返回直接实现 [http.RoundTripper] 的同源请求头注入器。
func (i *headerMapInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &headerMapRoundTripper{
		base:    base,
		origin:  i.origin,
		headers: i.headers,
		resolve: i.resolve,
	}
}

// headerMapRoundTripper 在每次 HTTP MCP 请求发出时校验同源并写入解析后的请求头。
type headerMapRoundTripper struct {
	base    http.RoundTripper
	origin  urlOrigin
	headers map[string]string
	resolve secretResolver
}

// RoundTrip 仅在目标 URL 与绑定源同源时注入配置的请求头；跨源或降级请求会删除这些头。
func (rt *headerMapRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if !rt.origin.allows(req.URL) {
		for k := range rt.headers {
			cloned.Header.Del(k)
		}
		stripHeaders(cloned.Header, "Authorization", "Proxy-Authorization", "X-Api-Key")
		return rt.base.RoundTrip(cloned)
	}
	for k, tmpl := range rt.headers {
		val, err := rt.resolve(tmpl)
		if err != nil {
			return nil, fmt.Errorf("botruntime: header %q: %w", k, err)
		}
		cloned.Header.Set(k, val)
	}
	return rt.base.RoundTrip(cloned)
}

// buildEnvFunc 构造在 stdio 子进程启动瞬间解析 `${secret.名称}` 并返回额外环境变量的回调。
func buildEnvFunc(endpointID string, env map[string]string, resolve secretResolver) func() ([]string, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return func() ([]string, error) {
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			val, err := resolve(env[k])
			if err != nil {
				return nil, fmt.Errorf("botruntime: stdio endpoint %q env %q: %w", endpointID, k, err)
			}
			out = append(out, k+"="+val)
		}
		return out, nil
	}
}
