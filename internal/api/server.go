package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/DimaGlobin/reservations/internal/chaos"
	"github.com/DimaGlobin/reservations/internal/store"
)

const (
	attrResourceType = attribute.Key("reservations.resource.type")
	attrCancelReason = attribute.Key("reservations.cancel.reason")
)

type Server struct {
	st        *store.Store
	created   metric.Int64Counter
	conflicts metric.Int64Counter
	cancelled metric.Int64Counter
	leadTime  metric.Float64Histogram
	ready     metric.Int64Gauge
}

var _ StrictServerInterface = (*Server)(nil)

func NewServer(st *store.Store) *Server {
	m := otel.Meter("reservations")
	s := &Server{st: st}
	s.created, _ = m.Int64Counter("reservations.created", metric.WithUnit("{reservation}"), metric.WithDescription("Успешно созданные брони"))
	s.conflicts, _ = m.Int64Counter("reservations.conflicts", metric.WithUnit("{conflict}"), metric.WithDescription("Попытки забронировать занятый слот"))
	s.cancelled, _ = m.Int64Counter("reservations.cancelled", metric.WithUnit("{reservation}"), metric.WithDescription("Отменённые брони"))
	s.leadTime, _ = m.Float64Histogram("reservations.lead_time", metric.WithUnit("h"), metric.WithDescription("За сколько часов до начала бронируют"),
		metric.WithExplicitBucketBoundaries(1, 6, 24, 72, 168, 720, 2160, 8760))
	s.ready, _ = m.Int64Gauge("reservations.ready", metric.WithDescription("Готовность принимать запросы: 1 — БД доступна, 0 — недоступна"))
	return s
}

func (s *Server) StartReadinessProbe(ctx context.Context) {
	go func() {
		check := func() {
			probeCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if s.st.Ping(probeCtx) != nil {
				s.ready.Record(ctx, 0)
				return
			}
			s.ready.Record(ctx, 1)
		}
		check()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check()
			}
		}
	}()
}

func (s *Server) ListResources(ctx context.Context, _ ListResourcesRequestObject) (ListResourcesResponseObject, error) {
	rs, err := s.st.ListResources(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListResources200JSONResponse, len(rs))
	for i, r := range rs {
		out[i] = Resource{Id: r.ID, Name: r.Name, Type: ResourceType(r.Type)}
	}
	return out, nil
}

func (s *Server) GetAvailability(ctx context.Context, req GetAvailabilityRequestObject) (GetAvailabilityResponseObject, error) {
	if _, err := s.st.ResourceType(ctx, req.Id); errors.Is(err, store.ErrNotFound) {
		return GetAvailability404JSONResponse{NotFoundJSONResponse{Message: "resource not found"}}, nil
	} else if err != nil {
		return nil, err
	}
	starts, err := s.st.FreeSlots(ctx, req.Id, req.Params.Date.Time)
	if err != nil {
		return nil, err
	}
	out := make(GetAvailability200JSONResponse, len(starts))
	for i, t := range starts {
		out[i] = Slot{Start: t.UTC(), End: t.Add(time.Hour).UTC()}
	}
	return out, nil
}

func (s *Server) CreateReservation(ctx context.Context, req CreateReservationRequestObject) (CreateReservationResponseObject, error) {
	b := req.Body
	if !b.End.After(b.Start) {
		return CreateReservation422JSONResponse{Message: "end must be after start"}, nil
	}
	if b.Customer == "" {
		return CreateReservation422JSONResponse{Message: "customer must not be empty"}, nil
	}
	rtype, err := s.st.ResourceType(ctx, b.ResourceId)
	if errors.Is(err, store.ErrNotFound) {
		return CreateReservation404JSONResponse{NotFoundJSONResponse{Message: "resource not found"}}, nil
	} else if err != nil {
		return nil, err
	}
	typeAttr := metric.WithAttributes(attrResourceType.String(rtype))

	id, err := s.st.Create(ctx, store.Reservation{ResourceID: b.ResourceId, Customer: b.Customer, Start: b.Start, End: b.End})
	switch {
	case errors.Is(err, store.ErrConflict):
		s.conflicts.Add(ctx, 1, typeAttr)
		slog.InfoContext(ctx, "reservation conflict", "resource_id", b.ResourceId, "start", b.Start)
		return CreateReservation409JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, store.ErrNotFound):
		return CreateReservation404JSONResponse{NotFoundJSONResponse{Message: "resource not found"}}, nil
	case err != nil:
		return nil, err
	}

	s.created.Add(ctx, 1, typeAttr)
	s.leadTime.Record(ctx, time.Until(b.Start).Hours(), typeAttr)
	slog.InfoContext(ctx, "reservation created", "reservation_id", id, "resource_id", b.ResourceId)
	return CreateReservation201JSONResponse{Id: id, ResourceId: b.ResourceId, Customer: b.Customer, Start: b.Start, End: b.End}, nil
}

func (s *Server) GetReservation(ctx context.Context, req GetReservationRequestObject) (GetReservationResponseObject, error) {
	r, err := s.st.Get(ctx, req.Id)
	if errors.Is(err, store.ErrNotFound) {
		return GetReservation404JSONResponse{NotFoundJSONResponse{Message: "reservation not found"}}, nil
	} else if err != nil {
		return nil, err
	}
	return GetReservation200JSONResponse{Id: r.ID, ResourceId: r.ResourceID, Customer: r.Customer, Start: r.Start.UTC(), End: r.End.UTC()}, nil
}

func (s *Server) CancelReservation(ctx context.Context, req CancelReservationRequestObject) (CancelReservationResponseObject, error) {
	rtype, err := s.st.Cancel(ctx, req.Id)
	if errors.Is(err, store.ErrNotFound) {
		return CancelReservation404JSONResponse{NotFoundJSONResponse{Message: "reservation not found"}}, nil
	} else if err != nil {
		return nil, err
	}
	s.cancelled.Add(ctx, 1, metric.WithAttributes(attrResourceType.String(rtype), attrCancelReason.String("user")))
	slog.InfoContext(ctx, "reservation cancelled", "reservation_id", req.Id)
	return CancelReservation204Response{}, nil
}

func (s *Server) Healthz(context.Context, HealthzRequestObject) (HealthzResponseObject, error) {
	return Healthz200JSONResponse{Status: "ok"}, nil
}

func (s *Server) Readyz(ctx context.Context, _ ReadyzRequestObject) (ReadyzResponseObject, error) {
	if err := s.st.Ping(ctx); err != nil {
		s.ready.Record(ctx, 0)
		slog.WarnContext(ctx, "not ready: database unavailable", "error", err)
		return Readyz503JSONResponse{Status: "database unavailable"}, nil
	}
	s.ready.Record(ctx, 1)
	return Readyz200JSONResponse{Status: "ok"}, nil
}

func (s *Server) SetChaos(ctx context.Context, req SetChaosRequestObject) (SetChaosResponseObject, error) {
	b := req.Body
	if b == nil || b.TailRatio == nil || *b.TailRatio < 0 || *b.TailRatio > 1 {
		return SetChaos422JSONResponse{Message: "tail_ratio must be between 0 and 1"}, nil
	}
	config := SetChaos200JSONResponse{TailRatio: *b.TailRatio}
	switch {
	case config.TailRatio == 0 && b.TailDelayMinMs == nil && b.TailDelayMaxMs == nil:
	case b.TailDelayMinMs == nil || b.TailDelayMaxMs == nil:
		return SetChaos422JSONResponse{Message: "both delay bounds are required"}, nil
	default:
		const maxDelayMS = math.MaxInt64 / int64(time.Millisecond)
		lo, hi := *b.TailDelayMinMs, *b.TailDelayMaxMs
		if lo < 0 || hi < lo || hi > maxDelayMS {
			return SetChaos422JSONResponse{Message: "delay bounds must satisfy 0 <= min <= max <= 9223372036854 ms"}, nil
		}
		config.TailDelayMinMs, config.TailDelayMaxMs = lo, hi
	}
	chaos.Set(chaos.Config{
		TailRatio: config.TailRatio,
		MinDelay:  time.Duration(config.TailDelayMinMs) * time.Millisecond,
		MaxDelay:  time.Duration(config.TailDelayMaxMs) * time.Millisecond,
	})
	slog.WarnContext(ctx, "chaos config changed", "tail_ratio", config.TailRatio, "min_ms", config.TailDelayMinMs, "max_ms", config.TailDelayMaxMs)
	return config, nil
}
