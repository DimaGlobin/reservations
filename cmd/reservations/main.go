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
	// В distroless нет curl: docker healthcheck вызывает сам бинарь.
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		resp, err := http.Get("http://localhost" + addr + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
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
	slog.Info("listening", "addr", addr)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	// Порядок важен: сначала дожидаемся запросов, потом закрываем БД, в конце — сбрасываем телеметрию.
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
		Middlewares: []api.MiddlewareFunc{chaos.Middleware, routeAttr}, // последний — внешний
	})
	return otelhttp.NewHandler(handler, "http.server",
		// Пробы не трейсим и не считаем в SLI.
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" && r.URL.Path != "/readyz" }),
	)
}

// routeAttr кладёт http.route (шаблон, напр. "/reservations/{id}") в серверный спан.
// otelhttp v0.72 берёт r.Pattern для имени спана и метрик, но не для атрибута спана.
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
