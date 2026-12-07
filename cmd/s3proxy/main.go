// Command s3proxy is an authenticating S3 gateway bound to one bucket.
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

	"slink.ws/s3proxy/internal/accesslog"
	"slink.ws/s3proxy/internal/auth"
	"slink.ws/s3proxy/internal/config"
	"slink.ws/s3proxy/internal/gateway"
	"slink.ws/s3proxy/internal/upstream"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "s3proxy:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	level, err := cfg.SlogLevel()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	up, err := upstream.New(upstream.Config{
		Endpoint:    cfg.Endpoint,
		Region:      cfg.Region,
		AccessKey:   cfg.AccessKey,
		SecretKey:   cfg.SecretKey,
		PayloadMode: string(cfg.PayloadMode),
	})
	if err != nil {
		return err
	}

	handler, err := gateway.New(gateway.Config{
		Bucket:    cfg.Bucket,
		MaxBytes:  cfg.MaxObjectBytes,
		Verifier:  auth.New(auth.Config{AccessKey: cfg.ClientAccessKey, SecretKey: cfg.ClientSecretKey, Region: cfg.Region}),
		Upstream:  up,
		AccessLog: accesslog.New(os.Stderr),
		Logger:    logger,
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: large downloads must not be cut off.
		IdleTimeout: 120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	logger.Info("s3proxy listening",
		"addr", cfg.Listen,
		"endpoint", cfg.Endpoint.String(),
		"bucket", cfg.Bucket,
		"payload_mode", string(cfg.PayloadMode),
	)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
