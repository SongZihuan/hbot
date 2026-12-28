package host

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/gofrs/flock"
)

type managedBot struct {
	id       string
	dir      string
	instance *botcore.Instance
	lock     *flock.Flock
	cancel   context.CancelFunc
	done     chan error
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
		return fmt.Errorf("host: bot %q already registered", id)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("host: create bot dir: %w", err)
	}
	lk := flock.New(filepath.Join(dataDir, ".lock"))
	locked, err := lk.TryLock()
	if err != nil {
		return fmt.Errorf("host: acquire lock for %q: %w", id, err)
	}
	if !locked {
		return fmt.Errorf("host: bot %q is already running (lock held)", id)
	}
	m.bots[id] = &managedBot{
		id:       id,
		dir:      dataDir,
		instance: inst,
		lock:     lk,
	}
	return nil
}

// StartAll connects and starts all registered bots concurrently.
func (m *Manager) StartAll(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.bots {
		if b.cancel != nil {
			continue
		}
		botCtx, cancel := context.WithCancel(ctx)
		if b.instance != nil {
			if err := b.instance.Start(botCtx); err != nil {
				cancel()
				return fmt.Errorf("host: start bot %q: %w", b.id, err)
			}
		}
		b.cancel = cancel
		b.done = make(chan error, 1)
		inst := b.instance
		done := b.done
		go func() {
			done <- inst.Run(botCtx)
		}()
	}
	return nil
}

// Wait blocks until all bots exit and returns the first non-nil error.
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

	var firstErr error
	for _, b := range bots {
		if b.cancel != nil {
			b.cancel()
		}
	}
	for _, b := range bots {
		if b.done != nil {
			if err := <-b.done; err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if err := b.instance.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := b.lock.Unlock(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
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
