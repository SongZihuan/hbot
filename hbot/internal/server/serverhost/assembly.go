package serverhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
)

func runServer(ctx context.Context, home, configPath string, logWriter io.Writer, activePair *atomic.Pointer[opsapi.PairManager]) error {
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
		return fmt.Errorf("serverhost: listen ops %s: %w", opsAddr, err)
	}
	activePair.Store(pair)
	defer activePair.Store(nil)

	opsSrv := &http.Server{
		Addr: opsAddr,
		Handler: opsapi.NewHandler(opsapi.Options{
			Bots:      rt,
			Bundles:   rt,
			Secrets:   rt.Secrets(),
			Tokens:    tokens,
			Pair:      pair,
			Version:   config.Version,
			OpsAddr:   opsAddr,
			StartedAt: time.Now().UTC(),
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
