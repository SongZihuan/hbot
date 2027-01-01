package localipc_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
)

func TestListenStatusLockAndStop(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "control.sock")
	srv, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	// Duplicate instance must fail with ErrAlreadyRunning.
	if _, err := localipc.Listen(localipc.Options{SocketPath: sock}); !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background())
	}()

	cli := localipc.NewClient(sock, 2*time.Second)
	st, err := cli.Status(context.Background())
	if err != nil || !st.OK || st.PID != os.Getpid() {
		t.Fatalf("unexpected status: %+v err=%v", st, err)
	}

	if err := cli.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server stop")
	}

	if _, err := cli.Status(context.Background()); !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning after stop, got %v", err)
	}
}
