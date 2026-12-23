package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"jarops/internal/ops"
	"jarops/internal/web"
)

//go:embed app.sh
var builtinScript []byte

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	configPath := flag.String("config", "config.yaml", "path to the YAML server settings")
	flag.Parse()

	absConfigPath, err := filepath.Abs(*configPath)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}
	file, err := os.Open(absConfigPath)
	if err != nil {
		return fmt.Errorf("open config: %w", err)
	}
	cfg, configErr := ops.LoadConfig(file)
	closeErr := file.Close()
	if configErr != nil {
		return configErr
	}
	if closeErr != nil {
		return fmt.Errorf("close config: %w", closeErr)
	}
	if !filepath.IsAbs(cfg.Server.DBPath) {
		cfg.Server.DBPath = filepath.Join(filepath.Dir(absConfigPath), cfg.Server.DBPath)
	}
	cfg.Server.DBPath = filepath.Clean(cfg.Server.DBPath)
	repository, err := ops.OpenRepository(cfg.Server.DBPath)
	if err != nil {
		return fmt.Errorf("open inventory database: %w", err)
	}
	defer repository.Close()
	inventory, err := repository.Inventory()
	if err != nil {
		return fmt.Errorf("load inventory: %w", err)
	}

	scriptPath, err := ops.InstallBuiltinScript(filepath.Dir(cfg.Server.DBPath), builtinScript)
	if err != nil {
		return fmt.Errorf("install built-in app script: %w", err)
	}
	manager, err := ops.NewPersistentManager(inventory, &ops.ScriptRunner{BuiltinScript: scriptPath}, repository)
	if err != nil {
		return err
	}
	monitor, err := ops.NewTCPMonitor(repository)
	if err != nil {
		return fmt.Errorf("load TCP monitors: %w", err)
	}
	server := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           web.NewHandlerWithTCPMonitor(cfg, manager, repository, monitor),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		// WriteTimeout is intentionally unset so authenticated SSE log streams
		// can remain open until the browser closes them.
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		monitor.Run(ctx)
	}()
	defer func() {
		stop()
		<-monitorDone
	}()
	// Closing the base context also stops long-lived log streams before Shutdown
	// waits for active handlers. Managed JAR jobs have their own lifetime.
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- server.ListenAndServe()
	}()

	select {
	case err := <-serveResult:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return fmt.Errorf("shutdown HTTP server: %w", err)
		}
		if err := <-serveResult; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	}
}
