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

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
)

func runDefaultApp(ctx context.Context, home, configPath string, logWriter io.Writer) error {
	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    home,
		ConfigPath: configPath,
		LogWriter:  logWriter,
	})
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()

	tokens, err := opsapi.OpenTokenStore(rt.Config().OpsTokensPath())
	if err != nil {
		return err
	}
	pair := opsapi.NewPairManager(tokens)
	opsAddr := rt.Config().Server.OpsAddr
	opsLn, err := net.Listen("tcp", opsAddr)
	if err != nil {
		return fmt.Errorf("host: listen ops %s: %w", opsAddr, err)
	}
	bindControlPair(home, pair)

	opsSrv := &http.Server{
		Addr: opsAddr,
		Handler: opsapi.NewHandler(opsapi.Options{
			Controller: rt,
			Tokens:     tokens,
			Pair:       pair,
			Version:    config.Version,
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

	if err := rt.Start(ctx); err != nil {
		shutdownOpsServer(opsSrv, opsLn)
		return err
	}
	<-ctx.Done()
	shutdownOpsServer(opsSrv, opsLn)
	return rt.Close()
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
