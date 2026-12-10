// Command rest runs the Baseveo rest service: a REST API over the tables of a Postgres schema.
package main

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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/baseveo/baseveo-go/gatewayauth"
	"github.com/baseveo/baseveo-go/requestid"
	"github.com/baseveo/baseveo-rest/internal/config"
	"github.com/baseveo/baseveo-rest/internal/health"
	"github.com/baseveo/baseveo-rest/internal/postgres"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// version is set at build time (-ldflags "-X main.version=v1.2.3") by the release image, and
// reported by /healthz.
var version = "dev"

const (
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 10 * time.Second
)

func main() {
	// Every log line written with a request's context carries the gateway's request ID. The
	// default handler cannot be wrapped: it writes through the log package, which SetDefault
	// sends back to slog.
	slog.SetDefault(slog.New(requestid.LogHandler(slog.NewTextHandler(os.Stderr, nil))))
	if err := run(); err != nil {
		slog.Error("service stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	settings, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	signalContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(signalContext, settings.DatabaseURL)
	if err != nil {
		return fmt.Errorf("create database pool: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(signalContext); err != nil {
		return fmt.Errorf("reach database: %w", err)
	}
	if err := postgres.Migrate(signalContext, pool); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	guard, err := gatewayauth.New(settings.GatewaySecret)
	if err != nil {
		return fmt.Errorf("create gateway guard: %w", err)
	}

	// Health checks stay outside the guard: they carry no identity and reveal nothing but the
	// version.
	router := http.NewServeMux()
	router.Handle("GET /healthz", health.NewHandler("rest", version))
	api := tables.NewHandler(postgres.NewDatabase(pool, settings.StatementTimeout), settings.Schemas, settings.MaxRows).Routes()
	router.Handle("/", guard.Wrap(api))

	address := ":" + settings.Port
	server := &http.Server{
		Addr:              address,
		Handler:           requestid.Middleware(router),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	serverErrors := make(chan error, 1)
	go func() {
		slog.Info("listening", "address", address, "schemas", settings.Schemas)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-signalContext.Done():
	}

	// A fresh context: the signal context is already cancelled at this point.
	shutdownContext, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return server.Shutdown(shutdownContext)
}
