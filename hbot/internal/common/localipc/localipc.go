package localipc

import (
	"context"
	"errors"
	"net/http"
	"time"
)

const (
	dirMode         = 0o700
	fileMode        = 0o600
	DefaultTimeout  = 5 * time.Second
	shutdownTimeout = 10 * time.Second
)

var (
	// ErrAlreadyRunning is returned when another process already holds the socket lock.
	ErrAlreadyRunning = errors.New("localipc: instance already running")
	// ErrNotRunning is returned when the client cannot reach the control socket.
	ErrNotRunning = errors.New("localipc: socket not available")
)

// Status is the default payload returned by GET /status.
type Status struct {
	OK  bool `json:"ok"`
	PID int  `json:"pid"`
}

// Options configures a localipc control server.
type Options struct {
	SocketPath string
	Handler    http.Handler
	OnShutdown func(context.Context) error
	StatusFunc func() any
}
