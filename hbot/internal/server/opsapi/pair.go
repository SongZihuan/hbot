package opsapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

// DefaultPairTTL 是一次性配对码签发后的默认有效时长。
const DefaultPairTTL = 10 * time.Minute

// pairError 表示携带 HTTP 状态码的配对业务错误。
type pairError struct {
	// status 是映射给 HTTP 响应的状态码。
	status int
	// msg 是返回给调用方的错误描述。
	msg string
}

// Error 返回配对错误的文本描述。
func (e *pairError) Error() string { return e.msg }

var (
	// ErrPairNotReady 表示尚未绑定 [TokenStore]，暂时无法签发或兑换配对码。
	ErrPairNotReady = &pairError{http.StatusServiceUnavailable, "ops pairing is not ready"}
	// ErrPairInvalidCode 表示配对码不存在、已过期或已被使用。
	ErrPairInvalidCode = &pairError{http.StatusUnauthorized, "invalid or expired pairing code"}
)

// pairEntry 记录单条内存配对码的 SHA-256 摘要及其元数据。
type pairEntry struct {
	// hash 是配对码明文的 SHA-256 摘要。
	hash [sha256.Size]byte
	// label 是签发时附带的可选默认标签。
	label string
	// revokeOld 指示兑换成功后是否吊销全部既有管理员令牌。
	revokeOld bool
	// expiresAt 是配对码失效的 UTC 时间。
	expiresAt time.Time
}

// PairManager 仅在内存中保存一次性配对码的 SHA-256 摘要，重启进程即自动作废。
type PairManager struct {
	// mu 保护 tokens 与 entries。
	mu sync.Mutex
	// tokens 是兑换成功后用于签发正式管理员令牌的存储。
	tokens *TokenStore
	// entries 保存尚未过期的配对码摘要，最多保留 16 条。
	entries []pairEntry
	// ttl 是签发新配对码时的有效期。
	ttl time.Duration
	// now 返回当前 UTC 时间，便于控制过期判断。
	now func() time.Time
}

// NewPairManager 创建一个绑定到 tokens 的 [PairManager]。
func NewPairManager(tokens *TokenStore) *PairManager {
	return &PairManager{
		tokens: tokens,
		ttl:    DefaultPairTTL,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// BindTokens 绑定或替换底层 [TokenStore]，并清空旧的内存配对码列表。
func (p *PairManager) BindTokens(tokens *TokenStore) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tokens = tokens
	p.entries = nil
}

// Issue 生成一个一次性配对码，仅在内存中保留其 SHA-256 摘要。
func (p *PairManager) Issue(req commonopsapi.PairIssueRequest) (commonopsapi.PairIssueResponse, error) {
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return commonopsapi.PairIssueResponse{}, err
	}
	code := hex.EncodeToString(raw)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil {
		return commonopsapi.PairIssueResponse{}, ErrPairNotReady
	}
	now := p.now()
	exp := now.Add(p.ttl)
	p.entries = slices.DeleteFunc(p.entries, func(e pairEntry) bool { return !now.Before(e.expiresAt) })
	if len(p.entries) >= 16 {
		p.entries = p.entries[1:]
	}
	p.entries = append(p.entries, pairEntry{
		hash:      sha256.Sum256([]byte(code)),
		label:     strings.TrimSpace(req.Label),
		revokeOld: req.RevokeOld,
		expiresAt: exp,
	})
	return commonopsapi.PairIssueResponse{
		Code:      code,
		Label:     strings.TrimSpace(req.Label),
		ExpiresAt: exp,
		RevokeOld: req.RevokeOld,
	}, nil
}

// Redeem 核销一个有效的一次性配对码，并签发新的持久化 Ops 管理员令牌。
func (p *PairManager) Redeem(req commonopsapi.PairRedeemRequest) (commonopsapi.PairRedeemResponse, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return commonopsapi.PairRedeemResponse{}, ErrPairInvalidCode
	}
	digest := sha256.Sum256([]byte(code))

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil {
		return commonopsapi.PairRedeemResponse{}, ErrPairNotReady
	}
	now := p.now()
	idx := p.findValidEntryLocked(digest, now)
	if idx < 0 {
		return commonopsapi.PairRedeemResponse{}, ErrPairInvalidCode
	}
	entry := p.entries[idx]
	p.entries = append(p.entries[:idx], p.entries[idx+1:]...)

	var revoked int
	if entry.revokeOld {
		n, err := p.tokens.RevokeAll()
		if err != nil {
			return commonopsapi.PairRedeemResponse{}, err
		}
		revoked = n
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = entry.label
	}
	issued, err := p.tokens.Issue(label)
	if err != nil {
		return commonopsapi.PairRedeemResponse{}, err
	}
	return commonopsapi.PairRedeemResponse{
		Token:            issued.Token,
		TokenID:          issued.ID,
		Label:            issued.Label,
		CreatedAt:        issued.CreatedAt,
		RevokedOldTokens: revoked,
	}, nil
}

// findValidEntryLocked 在已持有互斥锁时以常量时间比较查找匹配的未过期配对条目索引。
func (p *PairManager) findValidEntryLocked(digest [sha256.Size]byte, now time.Time) int {
	idx := -1
	for i, e := range p.entries {
		if now.Before(e.expiresAt) && subtle.ConstantTimeCompare(e.hash[:], digest[:]) == 1 {
			idx = i
		}
	}
	return idx
}

// HandleControlIssue 处理经本机 `control.sock` 发来的 `POST /pair` 请求。
func (p *PairManager) HandleControlIssue(w http.ResponseWriter, r *http.Request) {
	var req commonopsapi.PairIssueRequest
	if err := decodePairIssueBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	res, err := p.Issue(req)
	if err != nil {
		var pe *pairError
		if errors.As(err, &pe) {
			writeError(w, pe.status, pe.msg)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// decodePairIssueBody 读取可选的配对签发请求体；空体时保持 req 零值并返回 nil。
func decodePairIssueBody(r *http.Request, req *commonopsapi.PairIssueRequest) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, req)
}
