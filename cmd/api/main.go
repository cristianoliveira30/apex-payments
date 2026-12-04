// Command api wires the adapters to the core and starts the HTTP server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"apex-payments/internal/config"
	"apex-payments/internal/domain"
	"apex-payments/internal/gateway/fake"
	"apex-payments/internal/gateway/juntosefaz"
	apihttp "apex-payments/internal/http"
	"apex-payments/internal/repository/postgres"
	"apex-payments/internal/service"
	"apex-payments/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := migrate(ctx, db); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	var gw domain.PaymentGateway
	switch cfg.Gateway {
	case "fake":
		gw = fake.New(30 * time.Second)
	case "juntosefaz":
		gw = juntosefaz.New(cfg.JSFBaseURL, cfg.JSFToken)
	default:
		return fmt.Errorf("unknown PAYMENT_GATEWAY %q", cfg.Gateway)
	}

	svc := service.NewPaymentService(postgres.New(db), gw)
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           apihttp.NewRouter(svc, cfg.WebhookSecret),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second, // slow-body clients can't hold connections
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	slog.Info("listening", "port", cfg.Port, "gateway", cfg.Gateway)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// migrate applies embedded SQL files in name order (they are idempotent).
func migrate(ctx context.Context, db *pgxpool.Pool) error {
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		sql, err := migrations.FS.ReadFile(n)
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	return nil
}
