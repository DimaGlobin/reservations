// Package chaos — трек В: искусственный «хвост» задержек у доли запросов.
package chaos

import (
	"math"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
)

type Config struct {
	TailRatio          float64 // доля запросов с задержкой, 0 — выключено
	MinDelay, MaxDelay time.Duration
}

var cfg atomic.Pointer[Config]

func init() { cfg.Store(&Config{}) }

func Set(c Config) { cfg.Store(&c) }
func Get() Config  { return *cfg.Load() }

// Middleware задерживает только бизнес-роуты: пробы и /admin не трогаем,
// иначе /readyz начнёт «моргать» и защита от ложных падений сломается.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := Get()
		business := strings.HasPrefix(r.URL.Path, "/reservations") || strings.HasPrefix(r.URL.Path, "/resources")
		if business && c.TailRatio > 0 && rand.Float64() < c.TailRatio {
			ctx, span := otel.Tracer("reservations/chaos").Start(r.Context(), "chaos.tail_delay")
			select {
			case <-time.After(sample(c.MinDelay, c.MaxDelay)):
			case <-ctx.Done():
			}
			span.End()
		}
		next.ServeHTTP(w, r)
	})
}

func sample(lo, hi time.Duration) time.Duration {
	if hi <= lo {
		return lo
	}
	if lo <= 0 {
		return time.Duration(rand.Int64N(int64(hi) + 1))
	}

	minLog, maxLog := math.Log(float64(lo)), math.Log(float64(hi))
	sigma := (maxLog - minLog) / (2 * 1.96)
	value := math.Exp((minLog+maxLog)/2 + sigma*rand.NormFloat64())
	return time.Duration(min(max(value, float64(lo)), float64(hi)))
}
