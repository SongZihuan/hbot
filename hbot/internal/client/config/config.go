package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// DefaultFileName 是客户端配置文件的默认文件名。
	DefaultFileName = "client.yaml"
	// EnvOpsURL 指定远程 Ops 服务地址的环境变量名。
	EnvOpsURL = "HBOT_OPS_URL"
	// EnvOpsToken 指定远程 Ops 管理员令牌的环境变量名。
	EnvOpsToken = "HBOT_OPS_TOKEN"
)

// Config 保存本地 CLI 连接远程 Ops 控制面所需的配置项。
type Config struct {
	// OpsURL 是远程 Ops HTTP 控制面的基础 URL。
	OpsURL string `yaml:"ops_url,omitempty"`
	// OpsToken 是远程 Ops 管理员 Bearer 令牌。
	OpsToken string `yaml:"ops_token,omitempty"`
}

// ResolvedOps 保存按优先级合并后的客户端配置文件路径、Ops 地址与令牌。
type ResolvedOps struct {
	// Path 是解析后的 client.yaml 绝对路径。
	Path string
	// URL 是去除末尾斜杠后的有效远程 Ops 地址。
	URL string
	// Token 是有效的远程 Ops 管理员令牌。
	Token string
}

// ResolvePath 返回客户端配置文件路径：explicit 非空时返回其绝对路径，否则返回 `~/.hbot/client.yaml`。
func ResolvePath(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("client/config: resolve user home: %w", err)
	}
	return filepath.Join(home, ".hbot", DefaultFileName), nil
}

// Load 使用严格模式（KnownFields）读取 path 指向的客户端配置；文件不存在时返回空的 [Config]。
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("client/config: read %s: %w", path, err)
	}
	var cfg Config
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("client/config: parse %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Config{}, fmt.Errorf("client/config: %s must contain a single YAML document", path)
	}
	return cfg, nil
}

// Save 以 0600 权限将 cfg 原子写入 path。
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("client/config: create dir: %w", err)
	}
	raw, err := yaml.Marshal(&cfg)
	if err != nil {
		return fmt.Errorf("client/config: marshal: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("client/config: write temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("client/config: commit: %w", err)
	}
	return nil
}

// ResolveOps 按“命令行标志 > 环境变量 > client.yaml”优先级解析远程 Ops 连接参数。
func ResolveOps(configFlag, urlFlag, tokenFlag string) (ResolvedOps, error) {
	path, err := ResolvePath(configFlag)
	if err != nil {
		return ResolvedOps{}, err
	}
	cfg, err := Load(path)
	if err != nil {
		return ResolvedOps{}, err
	}
	opsURL := strings.TrimRight(firstNonEmpty(urlFlag, os.Getenv(EnvOpsURL), cfg.OpsURL), "/")
	opsToken := firstNonEmpty(tokenFlag, os.Getenv(EnvOpsToken), cfg.OpsToken)
	return ResolvedOps{Path: path, URL: opsURL, Token: opsToken}, nil
}

// firstNonEmpty 返回首个去除首尾空白后非空的字符串；全部为空时返回空串。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
