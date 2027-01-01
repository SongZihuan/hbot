package opsapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

// tokenPrefix 是所有签发的 Ops 管理员令牌明文统一前缀。
const tokenPrefix = "hbot_ops_"

// storedToken 是持久化在 `ops_tokens.json` 中的单条令牌记录（仅存 SHA-256 哈希）。
type storedToken struct {
	// ID 是令牌的稳定标识符。
	ID string `json:"id"`
	// Label 是可选备注标签。
	Label string `json:"label,omitempty"`
	// Hash 是令牌明文的 SHA-256 十六进制摘要。
	Hash string `json:"hash"`
	// CreatedAt 是令牌创建的 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// Revoked 指示该令牌是否已被吊销。
	Revoked bool `json:"revoked"`
}

// TokenStore 将 Ops 管理员令牌的 SHA-256 哈希持久化在权限为 0600 的 JSON 文件中。
type TokenStore struct {
	// mu 保护内存中的 tokens 列表与落盘写入。
	mu sync.Mutex
	// path 是令牌存储文件的绝对路径。
	path string
	// tokens 保存当前加载的全部令牌记录（含已吊销记录）。
	tokens []storedToken
}

// OpenTokenStore 加载或初始化位于 path 的 [TokenStore]。
func OpenTokenStore(path string) (*TokenStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("opsapi: token store path is required")
	}
	ts := &TokenStore{path: path}
	if err := ts.loadLocked(); err != nil {
		return nil, err
	}
	return ts, nil
}

// loadLocked 从磁盘读取令牌记录；文件不存在时视为空列表。
func (ts *TokenStore) loadLocked() error {
	raw, err := os.ReadFile(ts.path)
	if errors.Is(err, os.ErrNotExist) {
		ts.tokens = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("opsapi: read tokens: %w", err)
	}
	var list []storedToken
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &list); err != nil {
			return fmt.Errorf("opsapi: decode tokens: %w", err)
		}
	}
	ts.tokens = list
	return nil
}

// saveLocked 以临时文件加 rename 方式将令牌列表原子写入磁盘（0600 权限）。
func (ts *TokenStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(ts.path), 0o700); err != nil {
		return fmt.Errorf("opsapi: create token dir: %w", err)
	}
	raw, err := json.MarshalIndent(ts.tokens, "", "  ")
	if err != nil {
		return fmt.Errorf("opsapi: encode tokens: %w", err)
	}
	tmp := ts.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("opsapi: write tokens temp: %w", err)
	}
	if err := os.Rename(tmp, ts.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("opsapi: commit tokens: %w", err)
	}
	return nil
}

// Issue 创建并持久化一条新的 Ops 管理员令牌，仅这一次在返回值中包含明文令牌。
func (ts *TokenStore) Issue(label string) (commonopsapi.IssuedToken, error) {
	idBytes := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, idBytes); err != nil {
		return commonopsapi.IssuedToken{}, err
	}
	secBytes := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, secBytes); err != nil {
		return commonopsapi.IssuedToken{}, err
	}
	id := "tok_" + hex.EncodeToString(idBytes)
	plain := tokenPrefix + hex.EncodeToString(secBytes)
	sum := sha256.Sum256([]byte(plain))
	rec := storedToken{
		ID:        id,
		Label:     strings.TrimSpace(label),
		Hash:      hex.EncodeToString(sum[:]),
		CreatedAt: time.Now().UTC(),
		Revoked:   false,
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.tokens = append(ts.tokens, rec)
	if err := ts.saveLocked(); err != nil {
		return commonopsapi.IssuedToken{}, err
	}
	return commonopsapi.IssuedToken{
		TokenInfo: commonopsapi.TokenInfo{
			ID:        rec.ID,
			Label:     rec.Label,
			CreatedAt: rec.CreatedAt,
			Revoked:   rec.Revoked,
		},
		Token: plain,
	}, nil
}

// Verify 以常量时间比较校验 plain 是否匹配任意未吊销的管理员令牌。
func (ts *TokenStore) Verify(plain string) bool {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return false
	}
	sum := sha256.Sum256([]byte(plain))
	gotHex := hex.EncodeToString(sum[:])

	ts.mu.Lock()
	defer ts.mu.Unlock()
	matched := false
	for _, rec := range ts.tokens {
		if rec.Revoked {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(rec.Hash), []byte(gotHex)) == 1 {
			matched = true
		}
	}
	return matched
}

// List 返回全部令牌的元数据，按创建时间升序（同时间按 ID 升序）排列。
func (ts *TokenStore) List() []commonopsapi.TokenInfo {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]commonopsapi.TokenInfo, 0, len(ts.tokens))
	for _, rec := range ts.tokens {
		out = append(out, commonopsapi.TokenInfo{
			ID:        rec.ID,
			Label:     rec.Label,
			CreatedAt: rec.CreatedAt,
			Revoked:   rec.Revoked,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// HasActive 报告当前是否至少存在一条未吊销的管理员令牌。
func (ts *TokenStore) HasActive() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return slices.ContainsFunc(ts.tokens, func(rec storedToken) bool { return !rec.Revoked })
}

// Revoke 将指定 ID 的令牌标记为已吊销并落盘。
func (ts *TokenStore) Revoke(id string) error {
	id = strings.TrimSpace(id)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for i := range ts.tokens {
		if ts.tokens[i].ID == id {
			ts.tokens[i].Revoked = true
			return ts.saveLocked()
		}
	}
	return fmt.Errorf("opsapi: token %q not found", id)
}

// RevokeAll 将全部现有令牌标记为已吊销，返回本次实际吊销的活动令牌数量。
func (ts *TokenStore) RevokeAll() (int, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	count := 0
	for i := range ts.tokens {
		if !ts.tokens[i].Revoked {
			ts.tokens[i].Revoked = true
			count++
		}
	}
	if err := ts.saveLocked(); err != nil {
		return 0, err
	}
	return count, nil
}
