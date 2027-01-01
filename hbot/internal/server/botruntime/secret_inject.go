package botruntime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// secretResolver 按 botID 在发送请求或启动子进程时解析 `${secret.名称}` 模板。
type secretResolver func(tmpl string) (string, error)

// newSecretResolver 构造绑定到指定 botID 密钥空间的模板解析函数。
func newSecretResolver(s *secret.Service, botID string) secretResolver {
	return func(tmpl string) (string, error) {
		return config.ResolveSecretTemplate(tmpl, func(name string) (string, error) {
			return s.Get(botID, name)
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

// roundTripperFunc 把普通函数适配为 [http.RoundTripper]。
type roundTripperFunc func(*http.Request) (*http.Response, error)

// RoundTrip 调用 f 发送请求。
func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// llmAuthInjector 在 LLM HTTP 请求发出前解析 `api_key` 模板并注入鉴权头。
type llmAuthInjector struct {
	// header 是目标鉴权请求头名（OpenAI 为 Authorization，Anthropic 为 X-Api-Key）。
	header string
	// prefix 是拼接在密钥值前的固定前缀（如 `Bearer `）。
	prefix string
	// tmpl 是保留 `${secret.名称}` 原文的 `llm.api_key` 字段值。
	tmpl string
	// resolve 在请求发出时读取最新密钥并完成单次替换。
	resolve secretResolver
}

// RoundTripper 包装 base，仅在请求发出瞬间替换 `api_key` 模板中的密钥引用。
func (i *llmAuthInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		val, err := i.resolve(i.tmpl)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(val) == "" {
			return nil, fmt.Errorf("botruntime: resolved llm api_key is empty")
		}
		cloned := req.Clone(req.Context())
		cloned.Header.Set(i.header, i.prefix+val)
		return base.RoundTrip(cloned)
	})
}

// headerMapInjector 在 HTTP MCP 请求发出前逐项解析 headers 模板值并写入请求头。
type headerMapInjector struct {
	// headers 保存原始请求头映射（值保留 `${secret.名称}` 原文）。
	headers map[string]string
	// resolve 在请求发出时读取最新密钥并完成单次替换。
	resolve secretResolver
}

// RoundTripper 包装 base，仅在请求发出瞬间替换每个请求头值中的密钥引用。
func (i *headerMapInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		for k, tmpl := range i.headers {
			val, err := i.resolve(tmpl)
			if err != nil {
				return nil, fmt.Errorf("botruntime: header %q: %w", k, err)
			}
			cloned.Header.Set(k, val)
		}
		return base.RoundTrip(cloned)
	})
}

// stdioEnvBridge 通过 [botcore.EmbeddedMCPServer] 字节流桥接带自定义 `env` 的 stdio MCP 子进程。
//
// 密钥仅在子进程启动时解析并注入 `cmd.Env`，不经过命令行参数、数据库或日志。
type stdioEnvBridge struct {
	// id 是端点在当前 Bot 内的标识。
	id string
	// command 是待启动的可执行命令。
	command string
	// args 是传递给子进程的命令行参数。
	args []string
	// env 是待注入子进程的环境变量模板映射（值保留 `${secret.名称}` 原文）。
	env map[string]string
	// resolve 在启动子进程时读取最新密钥并完成单次替换。
	resolve secretResolver
}

// Name 返回该 MCP 端点的标识名称。
func (b *stdioEnvBridge) Name() string { return b.id }

// ServeStream 启动 stdio 子进程并将 rw 与其标准输入输出双向桥接。
func (b *stdioEnvBridge) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	env, err := b.buildEnv()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, b.command, b.args...)
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("botruntime: stdio endpoint %q stdin pipe: %w", b.id, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("botruntime: stdio endpoint %q stdout pipe: %w", b.id, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("botruntime: stdio endpoint %q start: %w", b.id, err)
	}
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		_, _ = io.Copy(stdin, rw)
		_ = stdin.Close()
	}()
	_, outErr := io.Copy(rw, stdout)
	_ = rw.Close()
	<-inDone
	waitErr := cmd.Wait()
	if outErr != nil {
		return outErr
	}
	return waitErr
}

// buildEnv 基于当前进程环境变量叠加解析后的 `env` 项，同名键以端点配置为准。
func (b *stdioEnvBridge) buildEnv() ([]string, error) {
	keys := make([]string, 0, len(b.env))
	for k := range b.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	overrides := make(map[string]string, len(b.env))
	for _, k := range keys {
		val, err := b.resolve(b.env[k])
		if err != nil {
			return nil, fmt.Errorf("botruntime: stdio endpoint %q env %q: %w", b.id, k, err)
		}
		overrides[k] = val
	}
	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok {
			if _, replaced := overrides[k]; replaced {
				continue
			}
		}
		out = append(out, entry)
	}
	for _, k := range keys {
		out = append(out, k+"="+overrides[k])
	}
	return out, nil
}

// cloneStringMap 复制字符串映射，避免外部修改影响已挂载的注入器或桥接器。
func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	cp := make(map[string]string, len(src))
	for k, v := range src {
		cp[k] = v
	}
	return cp
}
