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

	"github.com/baseveo/baseveo-go/callerrole"
	"github.com/baseveo/baseveo-go/gatewayauth"
	"github.com/baseveo/baseveo-go/readiness"
	"github.com/baseveo/baseveo-go/requestid"
	"github.com/baseveo/baseveo-rest/internal/config"
	"github.com/baseveo/baseveo-rest/internal/health"
	"github.com/baseveo/baseveo-rest/internal/postgres"
	"github.com/baseveo/baseveo-rest/internal/tables"
)

// version is set at build time (-ldflags "-X main.version=v1.2.3") by the release image, and
// reported by /healthz and /readyz.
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
	// "rest healthcheck" tells whether the service running in the same container is ready: the
	// image holds no other program to ask it.
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := readiness.Probe(context.Background(), config.Port(os.LookupEnv)); err != nil {
			slog.Error("healthcheck", "error", err)
			os.Exit(1)
		}
		return
	}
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

	if err := migrateAsOwner(signalContext, settings.OwnerDatabaseURL); err != nil {
		return err
	}
	pool, err := pgxpool.New(signalContext, settings.DatabaseURL)
	if err != nil {
		return fmt.Errorf("create database pool: %w", err)
	}
	defer pool.Close()
	// Requests run SQL the project writes: a RESET ROLE in it must not reach the owner.
	if err := callerrole.CheckLoginRole(signalContext, pool); err != nil {
		return fmt.Errorf("DATABASE_URL: %w", err)
	}

	guard, err := gatewayauth.New(settings.GatewaySecret)
	if err != nil {
		return fmt.Errorf("create gateway guard: %w", err)
	}

	// Health checks stay outside the guard: they carry no identity and reveal nothing but the
	// version.
	router := http.NewServeMux()
	router.Handle("GET /healthz", health.NewHandler("rest", version))
	router.Handle("GET "+readiness.Path, readiness.NewHandler("rest", version, slog.Default(), readiness.Check{Name: "database", Run: pool.Ping}))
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

// migrateAsOwner runs the migrations as the owner of the exposed schemas, then lets that
// connection go: no request ever runs on it.
func migrateAsOwner(ctx context.Context, ownerDatabaseURL string) error {
	ownerPool, err := pgxpool.New(ctx, ownerDatabaseURL)
	if err != nil {
		return fmt.Errorf("create owner database pool: %w", err)
	}
	defer ownerPool.Close()
	if err := postgres.Migrate(ctx, ownerPool); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}
