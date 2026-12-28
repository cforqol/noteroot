// Command noteroot-ai is the optional AI assistant sidecar (design
// docs/design/ai-assistant.md). It indexes allowlisted notebooks through the
// noteroot API and serves /health, /index/reconcile and the webhook receiver.
// noteroot behaves exactly as before when it is not running.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"noteroot/internal/ai/chat"
	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/config"
	"noteroot/internal/ai/embed"
	"noteroot/internal/ai/indexer"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/provider"
	"noteroot/internal/ai/retrieve"
	"noteroot/internal/ai/server"
	"noteroot/internal/ai/store"
	"noteroot/internal/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := realMain(ctx, os.Args[1:], os.Getenv, os.Stdout)
	stop()
	exit(code)
}

// exit is a seam so a test can run main.
var exit = os.Exit

// realMain runs the sidecar until ctx ends and returns the exit code.
func realMain(ctx context.Context, args []string, getenv func(string) string, out io.Writer) int {
	if err := run(ctx, args, getenv, out, nil); err != nil {
		slog.New(slog.NewJSONHandler(out, nil)).Error("fatal", "err", err)
		return 1
	}
	return 0
}

// listen is a seam so a test can hand run a listener that fails.
var listen = server.Listen

// run starts the sidecar and blocks until ctx ends. ready, when set, receives
// the listener address once it accepts connections.
func run(ctx context.Context, args []string, getenv func(string) string, logw io.Writer, ready func(net.Addr)) error {
	fs := flag.NewFlagSet("noteroot-ai", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "path to the sidecar TOML config")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(logw, version.String())
		return err
	}
	if *cfgPath == "" {
		return errors.New("-config is required")
	}
	cfg, err := config.Load(*cfgPath, getenv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(logw, &slog.HandlerOptions{Level: slog.LevelInfo}))
	log.Info("noteroot-ai starting", "version", version.String(), "bind", cfg.AI.Bind,
		"notebooks", len(cfg.Notebooks), "embedder_remote", cfg.AI.Embed.AllowRemote, "provider", cfg.AI.Provider != nil)
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}

	emb, err := embed.New(embed.Config{
		Endpoint: cfg.AI.Embed.Endpoint, Model: cfg.AI.Embed.Model, Batch: cfg.AI.Embed.Batch, AllowRemote: cfg.AI.Embed.AllowRemote,
	})
	if err != nil {
		return err
	}
	prov, err := provider.New(cfg.AI.Provider, provider.Options{}) // nil config: no client, no socket
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(cfg.AI.DataDir)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	nbs := map[string]server.Notebook{}
	for i := range cfg.Notebooks {
		nb := &cfg.Notebooks[i]
		if !nb.HasToken() {
			continue // the allowlist needs a token too: no token, no indexing
		}
		cl, err := nrclient.New(nb.NoterootURL, nb.Token, 0)
		if err != nil {
			return err
		}
		st, err := store.Open(dataDir, nb.Slug)
		if err != nil {
			return err
		}
		defer st.Close()
		ix := indexer.New(indexer.Options{
			Slug: nb.Slug, TokenName: nb.TokenName, Source: cl, Embedder: emb, Store: st,
			Ignored: nb.Ignored, MaxNoteBytes: cfg.AI.MaxNoteBytes, Chunk: chunker.OptionsFor(cfg.AI.ChunkCeiling),
			Interval: time.Duration(cfg.AI.ReconcileMinutes) * time.Minute, Log: log,
		})
		if err := ix.Load(); err != nil {
			return err
		}
		ret := &retrieve.Retriever{
			Slug: nb.Slug, Index: ix, Lex: cl, Log: log,
			Limits: retrieve.Limits{
				Floor: float32(cfg.AI.RelevanceFloor), MaxChunks: cfg.AI.MaxChunks, MaxTokens: cfg.AI.MaxInputTokens, PerFile: 2,
			},
		}
		ch := chat.New(chat.Options{
			Slug: nb.Slug, Retriever: ret, Index: ix, Store: st, Notes: cl, Provider: prov, ProviderCfg: cfg.AI.Provider,
			ProviderAllowed: cfg.ProviderAllowed(nb.Slug), MaxInputTokens: cfg.AI.MaxInputTokens,
			MaxOutputTokens: cfg.AI.MaxOutputTokens, DailyRuns: cfg.AI.DailyRuns, MonthlyUSD: cfg.AI.MonthlyUSD, Log: log,
		})
		nbs[nb.Slug] = server.Notebook{Index: ix, HookSecret: nb.WebhookSecret, Chat: ch}
		wg.Add(1)
		go func() { defer wg.Done(); ix.Run(ictx) }()
	}

	ln, err := listen(cfg.AI.Bind)
	if err != nil {
		return err
	}
	srv := server.New(server.Options{
		ProxySecret: cfg.ProxySecret, Notebooks: nbs, RemoteEmbedder: cfg.AI.Embed.AllowRemote,
		Provider: cfg.AI.Provider != nil, Log: log,
	})
	hs := srv.HTTPServer()
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	if ready != nil {
		ready(ln.Addr())
	}
	select {
	case <-ctx.Done():
	case err := <-errc:
		cancel()
		return err
	}
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutdown: %w", err)
	}
	log.Info("noteroot-ai stopped")
	return nil
}
