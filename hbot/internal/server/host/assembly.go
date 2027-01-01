package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
)

func runDefaultApp(ctx context.Context, home, configPath string, logWriter io.Writer) error {
	a, err := app.New(app.RunOptions{
		HomeDir:    home,
		ConfigPath: configPath,
		LogWriter:  logWriter,
	})
	if err != nil {
		return err
	}
	defer func() { _ = a.Stop() }()

	tokens, err := opsapi.OpenTokenStore(a.Config().OpsTokensPath())
	if err != nil {
		return err
	}
	pair := opsapi.NewPairManager(tokens)
	opsAddr := a.Config().Server.OpsAddr
	opsLn, err := net.Listen("tcp", opsAddr)
	if err != nil {
		return fmt.Errorf("host: listen ops %s: %w", opsAddr, err)
	}
	bindControlPair(home, pair)

	opsSrv := &http.Server{
		Addr: opsAddr,
		Handler: opsapi.NewHandler(opsapi.Options{
			Controller: a,
			Tokens:     tokens,
			Pair:       pair,
			Version:    app.Version,
			OpsAddr:    opsAddr,
			StartedAt:  time.Now().UTC(),
			ReadLogs: func(_ context.Context, lines int, w io.Writer) error {
				return readLogTail(home, lines, w)
			},
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := opsSrv.Serve(opsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_, _ = fmt.Fprintf(logWriter, "opsapi server error (%s): %v\n", opsAddr, err)
		}
	}()

	if err := a.Start(ctx); err != nil {
		shutdownOpsServer(opsSrv, opsLn)
		return err
	}
	<-ctx.Done()
	shutdownOpsServer(opsSrv, opsLn)
	return a.Stop()
}

func shutdownOpsServer(srv *http.Server, ln net.Listener) {
	if srv != nil {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(sCtx)
		sCancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

var (
	pairRegistryMu sync.Mutex
	pairRegistry   = make(map[string]*opsapi.PairManager)
)

func bindControlPair(home string, pair *opsapi.PairManager) {
	pairRegistryMu.Lock()
	defer pairRegistryMu.Unlock()
	if pair == nil {
		delete(pairRegistry, home)
		return
	}
	pairRegistry[home] = pair
}

func getControlPair(home string) *opsapi.PairManager {
	pairRegistryMu.Lock()
	defer pairRegistryMu.Unlock()
	return pairRegistry[home]
}
