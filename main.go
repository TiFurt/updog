// Command updog runs the UpDog uptime-monitor web server: a single static
// binary that serves a dashboard for checking a list of URLs concurrently.
//
// main.go is wiring only — configuration, dependency construction, and a
// graceful shutdown loop. The interesting logic lives in internal/checker.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/TiFurt/updog/internal/checker"
	"github.com/TiFurt/updog/internal/config"
	"github.com/TiFurt/updog/internal/server"
	"github.com/TiFurt/updog/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	cfg := config.Load()

	chk := checker.New(
		checker.WithTimeout(cfg.Timeout),
		checker.WithMaxConcurrency(cfg.MaxConcurrency),
		checker.WithUserAgent(cfg.UserAgent),
		checker.WithAllowPrivate(cfg.AllowPrivate),
	)

	srv, err := server.New(chk, web.Templates(), web.Static(), cfg.MaxURLs, cfg.DefaultURLs, log)
	if err != nil {
		log.Error("failed to build server", "err", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second, // slowloris guard
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second, // > check timeout so slow batches finish
		IdleTimeout:       60 * time.Second,
	}

	// SIGTERM is what Render sends on redeploy; SIGINT is Ctrl-C locally.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("updog listening", "addr", httpServer.Addr, "timeout", cfg.Timeout.String(), "maxConcurrency", cfg.MaxConcurrency)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server error", "err", err)
			stop() // unblock main so the process exits
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
		os.Exit(1)
	}
	log.Info("stopped")
}
