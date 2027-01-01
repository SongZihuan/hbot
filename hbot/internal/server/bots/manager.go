package bots

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/gofrs/flock"
)

// BotStatus reports the runtime status of a managed bot instance.
type BotStatus struct {
	ID        string    `json:"id"`
	State     string    `json:"state"` // registered, running, stopped, failed, error
	StartedAt time.Time `json:"started_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

type managedBot struct {
	id        string
	dir       string
	instance  *botcore.Instance
	lock      *flock.Flock
	cancel    context.CancelFunc
	done      chan error
	state     string
	startedAt time.Time
	lastError string
}

// Manager coordinates 1..N botcore instances with per-bot single-instance file locks.
type Manager struct {
	mu   sync.Mutex
	bots map[string]*managedBot
}

// NewManager creates an empty Manager.
func NewManager() *Manager {
	return &Manager{bots: make(map[string]*managedBot)}
}

// Register acquires a per-bot flock under dataDir/.lock and registers inst.
func (m *Manager) Register(id, dataDir string, inst *botcore.Instance) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.bots[id]; exists {
		return fmt.Errorf("bots: bot %q already registered", id)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("bots: create bot dir: %w", err)
	}
	lk := flock.New(filepath.Join(dataDir, ".lock"))
	locked, err := lk.TryLock()
	if err != nil {
		return fmt.Errorf("bots: acquire lock for %q: %w", id, err)
	}
	if !locked {
		return fmt.Errorf("bots: bot %q is already running (lock held)", id)
	}
	m.bots[id] = &managedBot{
		id:       id,
		dir:      dataDir,
		instance: inst,
		lock:     lk,
		state:    "registered",
	}
	return nil
}

// Start connects and starts a single registered bot.
func (m *Manager) Start(ctx context.Context, id string) error {
	m.mu.Lock()
	b, ok := m.bots[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("bots: bot %q not registered", id)
	}
	if b.cancel != nil {
		m.mu.Unlock()
		return nil
	}
	botCtx, cancel := context.WithCancel(ctx)
	inst := b.instance
	m.mu.Unlock()

	if inst != nil {
		if err := inst.Start(botCtx); err != nil {
			cancel()
			m.mu.Lock()
			if cur, exists := m.bots[id]; exists && cur == b {
				cur.state = "failed"
				cur.lastError = err.Error()
			}
			m.mu.Unlock()
			return fmt.Errorf("bots: start bot %q: %w", id, err)
		}
	}

	done := make(chan error, 1)
	m.mu.Lock()
	b.cancel = cancel
	b.done = done
	b.state = "running"
	b.startedAt = time.Now().UTC()
	b.lastError = ""
	m.mu.Unlock()

	go func() {
		var err error
		if inst != nil {
			err = inst.Run(botCtx)
		} else {
			<-botCtx.Done()
		}
		m.mu.Lock()
		if cur, exists := m.bots[id]; exists && cur == b {
			if err != nil {
				cur.state = "error"
				cur.lastError = err.Error()
			} else {
				cur.state = "stopped"
			}
		}
		m.mu.Unlock()
		done <- err
	}()
	return nil
}

// StartAll 连接并启动全部已注册 Bot。
//
// 单个 Bot 启动失败时记录该 Bot 的 failed 状态，并继续启动其余 Bot。
// 返回值是遇到的第一个启动错误；全部成功时返回 nil。
func (m *Manager) StartAll(ctx context.Context) error {
	ids := m.ListIDs()
	var firstErr error
	for _, id := range ids {
		if err := m.Start(ctx, id); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Stop cancels a single bot, waits for exit, closes its instance, releases its lock,
// and removes it from the active map.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	b, ok := m.bots[id]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	delete(m.bots, id)
	m.mu.Unlock()

	return stopManagedBot(b)
}

func stopManagedBot(b *managedBot) error {
	if b.cancel != nil {
		b.cancel()
	}
	var firstErr error
	if b.done != nil {
		if err := <-b.done; err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if b.instance != nil {
		if err := b.instance.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if b.lock != nil {
		if err := b.lock.Unlock(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Wait blocks until all currently running bots exit and returns the first non-nil error.
func (m *Manager) Wait() error {
	m.mu.Lock()
	bots := make([]*managedBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.Unlock()

	var firstErr error
	for _, b := range bots {
		if b.done != nil {
			if err := <-b.done; err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// StopAll cancels all bots, waits for exit, closes instances, and releases file locks.
func (m *Manager) StopAll() error {
	m.mu.Lock()
	bots := make([]*managedBot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.bots = make(map[string]*managedBot)
	m.mu.Unlock()

	for _, b := range bots {
		if b.cancel != nil {
			b.cancel()
		}
	}
	var firstErr error
	for _, b := range bots {
		if err := stopManagedBot(b); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// IsRunning reports whether bot id is currently registered and running.
func (m *Manager) IsRunning(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bots[id]
	return ok && b.state == "running"
}

// ListIDs returns sorted IDs of currently registered bots.
func (m *Manager) ListIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.bots))
	for id := range m.bots {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Statuses returns sorted runtime status snapshots for all registered bots.
func (m *Manager) Statuses() []BotStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]BotStatus, 0, len(m.bots))
	for _, b := range m.bots {
		out = append(out, BotStatus{
			ID:        b.id,
			State:     b.state,
			StartedAt: b.startedAt,
			LastError: b.lastError,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
