package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/httpapi"
	"noteroot/internal/log"
	"noteroot/internal/notebooks"
	"noteroot/internal/version"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println(version.String())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "decrypt" {
		os.Exit(runDecrypt(os.Args[2:], os.Stdin, os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "backup-drill" {
		os.Exit(runBackupDrill(os.Args[2:], os.Stdin, os.Getenv, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		os.Exit(runHashPassword(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if err := run(); err != nil {
		fatal(os.Stdout, err)
		os.Exit(1)
	}
}

// fatal writes the error that ends the process as a log line, in the
// format and on the stream of every other line. It builds its own
// logger because the failure may be the configuration itself, before
// any log level is known.
func fatal(w io.Writer, err error) {
	slog.New(slog.NewJSONHandler(w, nil)).Error("fatal", "err", err)
}

// announceVersion logs the running version and exports it as
// APP_VERSION / APP_BUILD_NUMBER. Neither holds a secret.
func announceVersion(logger *slog.Logger) {
	version.SetEnv(os.Setenv)
	logger.Info("version", "version", version.String(), "build", version.BuildNumber())
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := log.New(cfg.LogLevel)
	announceVersion(logger)

	reg, problems := notebooks.Open(cfg.DataDir)
	for _, p := range problems {
		logger.Warn("notebook problem", "err", p)
	}
	logger.Info("started", "notebooks", len(reg.List()), "auth", cfg.AuthMode, "trusted_proxies", cfg.TrustedProxies.String())

	srv := httpapi.New(cfg, logger, reg)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutCtx)
}
