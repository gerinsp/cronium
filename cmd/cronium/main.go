package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gerinsp/cronium/internal/cronium"
)

var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	var (
		addr            = flag.String("addr", envString("CRONIUM_ADDR", ":8090"), "HTTP listen address")
		databaseURL     = flag.String("database-url", envString("CRONIUM_DATABASE_URL", "postgres://cronium@localhost:5432/cronium?sslmode=disable"), "PostgreSQL connection URL")
		workerID        = flag.String("worker-id", envString("CRONIUM_WORKER_ID", hostnameWorkerID()), "scheduler worker id")
		tickEvery       = flag.Duration("tick", envDuration("CRONIUM_TICK", time.Second), "scheduler tick interval")
		callbackTimeout = flag.Duration("callback-timeout", envDuration("CRONIUM_CALLBACK_TIMEOUT", 20*time.Second), "callback HTTP timeout")
	)
	flag.Parse()

	environment := strings.ToLower(envString("CRONIUM_ENV", "development"))
	loggerOptions := &slog.HandlerOptions{Level: slog.LevelInfo}
	var logHandler slog.Handler = slog.NewTextHandler(os.Stdout, loggerOptions)
	if environment == "production" || strings.EqualFold(os.Getenv("CRONIUM_LOG_FORMAT"), "json") {
		logHandler = slog.NewJSONHandler(os.Stdout, loggerOptions)
	}
	logger := slog.New(logHandler)

	serverOptions := cronium.DefaultServerOptions()
	serverOptions.APIKey = os.Getenv("CRONIUM_API_KEY")
	serverOptions.DashboardUsername = os.Getenv("CRONIUM_DASHBOARD_USERNAME")
	serverOptions.DashboardPassword = os.Getenv("CRONIUM_DASHBOARD_PASSWORD")
	serverOptions.AllowedOrigins = envList("CRONIUM_ALLOWED_ORIGINS")
	serverOptions.PublicAPIBaseURL = envString("CRONIUM_PUBLIC_API_BASE_URL", "")
	serverOptions.DashboardEnabled = envBool("CRONIUM_DASHBOARD_ENABLED", true)
	serverOptions.MaxRequestBodyBytes = envInt64("CRONIUM_MAX_REQUEST_BODY_BYTES", 1<<20)
	serverOptions.Version = strings.TrimSpace(version)
	serverOptions.Commit = strings.TrimSpace(commit)
	callbackSigningSecret := os.Getenv("CRONIUM_CALLBACK_SIGNING_SECRET")
	if err := validateProductionConfig(environment, serverOptions, callbackSigningSecret); err != nil {
		logger.Error("invalid production configuration", "error", err)
		os.Exit(1)
	}
	if environment == "production" && *callbackTimeout >= cronium.RunLockTimeout {
		logger.Error("invalid production configuration", "error", "CRONIUM_CALLBACK_TIMEOUT must be less than 5 minutes")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := cronium.OpenPostgresStore(ctx, *databaseURL)
	if err != nil {
		logger.Error("open postgres store", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: *callbackTimeout,
		ExpectContinueTimeout: time.Second,
	}
	dispatcher := cronium.NewDispatcherWithSigningSecret(
		&http.Client{Transport: transport, Timeout: *callbackTimeout},
		store,
		logger,
		callbackSigningSecret,
	)
	scheduler := cronium.NewScheduler(store, dispatcher, logger, *workerID, *tickEvery)
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		scheduler.Run(ctx)
	}()

	server := cronium.NewServerWithOptions(store, scheduler, logger, serverOptions)
	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           server.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		logger.Info("cronium listening", "addr", *addr, "worker_id", *workerID)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("http server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("http shutdown failed", "error", err)
	}
	select {
	case <-schedulerDone:
		logger.Info("scheduler stopped")
	case <-time.After(*callbackTimeout + time.Second):
		logger.Warn("scheduler shutdown timed out")
	}
}

func envString(key string, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if value := os.Getenv(key); value != "" {
		parsed, err := time.ParseDuration(value)
		if err == nil {
			return parsed
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt64(key string, fallback int64) int64 {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 1 {
		return fallback
	}
	return parsed
}

func envList(key string) []string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func validateProductionConfig(environment string, options cronium.ServerOptions, callbackSigningSecret string) error {
	if environment != "production" {
		return nil
	}
	if len(strings.TrimSpace(options.APIKey)) < 32 {
		return errors.New("CRONIUM_API_KEY must contain at least 32 characters")
	}
	if len(callbackSigningSecret) < 32 {
		return errors.New("CRONIUM_CALLBACK_SIGNING_SECRET must contain at least 32 characters")
	}
	if options.DashboardEnabled {
		if strings.TrimSpace(options.DashboardUsername) == "" {
			return errors.New("CRONIUM_DASHBOARD_USERNAME is required when the dashboard is enabled")
		}
		if len(options.DashboardPassword) < 16 {
			return errors.New("CRONIUM_DASHBOARD_PASSWORD must contain at least 16 characters")
		}
	}
	for _, origin := range options.AllowedOrigins {
		if origin == "*" {
			return errors.New("CRONIUM_ALLOWED_ORIGINS cannot contain * in production")
		}
		if err := validateOrigin(origin); err != nil {
			return errors.New("CRONIUM_ALLOWED_ORIGINS contains an invalid origin: " + origin)
		}
	}
	if baseURL := strings.TrimSpace(options.PublicAPIBaseURL); baseURL != "" && !strings.HasPrefix(baseURL, "/") {
		parsed, err := url.Parse(baseURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("CRONIUM_PUBLIC_API_BASE_URL must be a relative path or an absolute HTTP/HTTPS URL")
		}
	}
	return nil
}

func validateOrigin(value string) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("invalid origin")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return errors.New("origin must not include credentials, path, query, or fragment")
	}
	return nil
}

func hostnameWorkerID() string {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return "cronium-local"
	}
	return hostname
}
