package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/DimaGlobin/reservations/internal/api"
	"github.com/DimaGlobin/reservations/internal/chaos"
	"github.com/DimaGlobin/reservations/internal/store"
	"github.com/DimaGlobin/reservations/internal/telemetry"
)

const addr = ":8000"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		client := http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://localhost" + addr + "/healthz")
		if err != nil {
			os.Exit(1)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.ErrorContext(context.Background(), "fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownOTel, err := telemetry.Setup(ctx, env("SERVICE_VERSION", "0.1.0"))
	if err != nil {
		return err
	}

	st, err := store.New(ctx, env("DATABASE_URL", "postgres://reservations:reservations@localhost:5432/reservations"))
	if err != nil {
		return err
	}

	apiServer := api.NewServer(st)
	apiServer.StartReadinessProbe(ctx)
	srv := &http.Server{Addr: addr, Handler: newHandlerWithServer(apiServer), ReadHeaderTimeout: 5 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	slog.InfoContext(ctx, "listening", "addr", addr)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shCtx)
	st.Close()
	return errors.Join(err, shutdownOTel(shCtx))
}

func newHandler(st *store.Store) http.Handler {
	return newHandlerWithServer(api.NewServer(st))
}

func newHandlerWithServer(server *api.Server) http.Handler {
	strict := api.NewStrictHandlerWithOptions(server, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadRequest)
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			span := trace.SpanFromContext(r.Context())
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			slog.ErrorContext(r.Context(), "request failed", "error", err, "http.route", r.Pattern)
			http.Error(w, "internal error", http.StatusInternalServerError)
		},
	})
	mux := http.NewServeMux()
	handler := api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseRouter:  mux,
		Middlewares: []api.MiddlewareFunc{chaos.Middleware, routeAttr},
	})
	return otelhttp.NewHandler(handler, "http.server",
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" && r.URL.Path != "/readyz" }),
	)
}

func routeAttr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, route, _ := strings.Cut(r.Pattern, " ")
		trace.SpanFromContext(r.Context()).SetAttributes(semconv.HTTPRoute(route))
		next.ServeHTTP(w, r)
	})
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
