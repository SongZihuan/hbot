package app

import (
	"context"
	"errors"
	"strings"

	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
	clientops "github.com/SongZihuan/hbot/hbot/internal/client/ops"
)

// ErrURLRequired 表示未配置远程 Ops 服务地址。
var ErrURLRequired = errors.New("remote ops URL not configured (run `hbot ops pair` or pass --url)")

// ErrPairURLRequired 表示配对时未提供远程 Ops 服务地址。
var ErrPairURLRequired = errors.New("--url is required for pairing")

// ErrCodeRequired 表示配对时缺少一次性配对码。
var ErrCodeRequired = errors.New("--code is required for pairing")

// Options 是连接远程 Ops 服务的命令行覆写参数，空值表示不覆写。
type Options struct {
	// ConfigPath 是 client.yaml 路径覆写（默认 `~/.hbot/client.yaml`）。
	ConfigPath string
	// URL 是远程 Ops 服务地址覆写。
	URL string
	// Token 是远程 Ops 管理员令牌覆写。
	Token string
}

// PairResult 是配对成功后的结果摘要，不含令牌明文。
type PairResult struct {
	// URL 是完成配对的远程 Ops 服务地址。
	URL string
	// TokenID 是新签发令牌的编号。
	TokenID string
	// ConfigPath 是写入令牌的 client.yaml 路径。
	ConfigPath string
}

// Connect 按“命令行 > 环境变量 > client.yaml”解析连接参数并构造远程 Ops 客户端。
func Connect(opts Options) (*clientops.Client, error) {
	resolved, err := clientcfg.ResolveOps(opts.ConfigPath, opts.URL, opts.Token)
	if err != nil {
		return nil, err
	}
	if resolved.URL == "" {
		return nil, ErrURLRequired
	}
	return clientops.New(resolved.URL, resolved.Token, 0)
}

// Pair 用一次性配对码兑换管理员令牌，并把服务地址与令牌写回 client.yaml。
func Pair(ctx context.Context, opts Options, code, label string) (PairResult, error) {
	resolved, err := clientcfg.ResolveOps(opts.ConfigPath, opts.URL, opts.Token)
	if err != nil {
		return PairResult{}, err
	}
	if resolved.URL == "" {
		return PairResult{}, ErrPairURLRequired
	}
	if strings.TrimSpace(code) == "" {
		return PairResult{}, ErrCodeRequired
	}
	cli, err := clientops.New(resolved.URL, "", 0)
	if err != nil {
		return PairResult{}, err
	}
	res, err := cli.RedeemPair(ctx, code, label)
	if err != nil {
		return PairResult{}, err
	}
	cfg, err := clientcfg.Load(resolved.Path)
	if err != nil {
		return PairResult{}, err
	}
	cfg.OpsURL, cfg.OpsToken = resolved.URL, res.Token
	if err := clientcfg.Save(resolved.Path, cfg); err != nil {
		return PairResult{}, err
	}
	return PairResult{URL: resolved.URL, TokenID: res.TokenID, ConfigPath: resolved.Path}, nil
}
