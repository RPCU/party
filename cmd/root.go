// Package cmd implements the party command line: `serve` (the default)
// and `version`.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RPCU/party/internal/auth"
	"github.com/RPCU/party/internal/config"
	"github.com/RPCU/party/internal/media"
	"github.com/RPCU/party/internal/room"
	"github.com/RPCU/party/internal/server"
	"github.com/RPCU/party/internal/store"
)

// Version and Commit are set at build time with -ldflags -X.
var (
	Version = "dev"
	Commit  = "unknown"
)

// Execute runs the command named by args and returns the process exit code.
func Execute(args []string) int {
	command := "serve"
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "serve":
		log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
		if err := serve(log); err != nil {
			log.Error("stopped", "error", err)
			return 1
		}
		return 0
	case "version":
		fmt.Printf("party %s (%s)\n", Version, Commit)
		return 0
	case "link", "follow", "start", "mine":
		if err := desktop(command, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "party:", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
}

func newServer(cfg config.Config, log *slog.Logger) (*server.Server, *store.Store, error) {
	path := cfg.DataFile
	if cfg.Demo {
		path = ""
	}
	st, err := store.Open(path, func(string, room.State) {})
	if err != nil {
		return nil, nil, err
	}
	var a *auth.Auth
	if !cfg.Demo {
		if a, err = auth.New(cfg, log, st); err != nil {
			return nil, nil, err
		}
	}
	srv, err := server.New(cfg, log, st, a, media.NewYouTube())
	return srv, st, err
}

func serve(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	srv, st, err := newServer(cfg, log)
	if err != nil {
		return err
	}
	h := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	go srv.Run(ctx)
	h.RegisterOnShutdown(srv.Close)
	errCh := make(chan error, 1)
	go func() { errCh <- h.ListenAndServe() }()
	log.Info("serving", "addr", h.Addr, "demo", cfg.Demo, "version", Version, "commit", Commit)
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	return errors.Join(h.Shutdown(shutdown), st.Save())
}
