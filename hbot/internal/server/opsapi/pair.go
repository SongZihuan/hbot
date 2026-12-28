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
)

// DefaultPairTTL is how long an issued one-time pairing code remains valid.
const DefaultPairTTL = 10 * time.Minute

type pairError struct {
	status int
	msg    string
}

func (e *pairError) Error() string { return e.msg }

var (
	// ErrPairNotReady indicates the token store has not been bound yet.
	ErrPairNotReady = &pairError{http.StatusServiceUnavailable, "ops pairing is not ready"}
	// ErrPairInvalidCode indicates an unknown, expired, or already-used pairing code.
	ErrPairInvalidCode = &pairError{http.StatusUnauthorized, "invalid or expired pairing code"}
)

// PairIssueRequest is sent over control.sock POST /pair.
type PairIssueRequest struct {
	Label     string `json:"label,omitempty"`
	RevokeOld bool   `json:"revoke_old,omitempty"`
}

// PairIssueResponse returns the one-time pairing code (kept strictly in memory).
type PairIssueResponse struct {
	Code      string    `json:"code"`
	Label     string    `json:"label,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	RevokeOld bool      `json:"revoke_old,omitempty"`
}

// PairRedeemRequest is sent to POST /v1/ops/pair/exchange.
type PairRedeemRequest struct {
	Code  string `json:"code"`
	Label string `json:"label,omitempty"`
}

// PairRedeemResponse returns the newly issued admin token.
type PairRedeemResponse struct {
	Token            string    `json:"token"`
	TokenID          string    `json:"token_id"`
	Label            string    `json:"label,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	RevokedOldTokens int       `json:"revoked_old_tokens,omitempty"`
}

type pairEntry struct {
	hash      [sha256.Size]byte
	label     string
	revokeOld bool
	expiresAt time.Time
}

// PairManager stores one-time pairing code SHA-256 digests strictly in memory.
type PairManager struct {
	mu      sync.Mutex
	tokens  *TokenStore
	entries []pairEntry
	ttl     time.Duration
	now     func() time.Time
}

// NewPairManager creates a PairManager bound to tokens.
func NewPairManager(tokens *TokenStore) *PairManager {
	return &PairManager{
		tokens: tokens,
		ttl:    DefaultPairTTL,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// BindTokens binds or replaces the TokenStore.
func (p *PairManager) BindTokens(tokens *TokenStore) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tokens = tokens
	p.entries = nil
}

// Issue generates a one-time pairing code and keeps only its SHA-256 digest in memory.
func (p *PairManager) Issue(req PairIssueRequest) (PairIssueResponse, error) {
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return PairIssueResponse{}, err
	}
	code := hex.EncodeToString(raw)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil {
		return PairIssueResponse{}, ErrPairNotReady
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
	return PairIssueResponse{
		Code:      code,
		Label:     strings.TrimSpace(req.Label),
		ExpiresAt: exp,
		RevokeOld: req.RevokeOld,
	}, nil
}

// Redeem consumes a valid pairing code and issues a new Ops admin token.
func (p *PairManager) Redeem(req PairRedeemRequest) (PairRedeemResponse, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return PairRedeemResponse{}, ErrPairInvalidCode
	}
	digest := sha256.Sum256([]byte(code))

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil {
		return PairRedeemResponse{}, ErrPairNotReady
	}
	now := p.now()
	idx := -1
	for i, e := range p.entries {
		if now.Before(e.expiresAt) && subtle.ConstantTimeCompare(e.hash[:], digest[:]) == 1 {
			idx = i
		}
	}
	if idx < 0 {
		return PairRedeemResponse{}, ErrPairInvalidCode
	}
	entry := p.entries[idx]
	p.entries = append(p.entries[:idx], p.entries[idx+1:]...)

	var revoked int
	if entry.revokeOld {
		n, err := p.tokens.RevokeAll()
		if err != nil {
			return PairRedeemResponse{}, err
		}
		revoked = n
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = entry.label
	}
	issued, err := p.tokens.Issue(label)
	if err != nil {
		return PairRedeemResponse{}, err
	}
	return PairRedeemResponse{
		Token:            issued.Token,
		TokenID:          issued.ID,
		Label:            issued.Label,
		CreatedAt:        issued.CreatedAt,
		RevokedOldTokens: revoked,
	}, nil
}

// HandleControlIssue handles POST /pair over localipc control.sock.
func (p *PairManager) HandleControlIssue(w http.ResponseWriter, r *http.Request) {
	var req PairIssueRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid request body")
				return
			}
		}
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
