// Package store — доступ к Postgres через pgxpool; DB-спаны даёт otelpgx.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("slot already reserved")
)

type Resource struct {
	ID         int64
	Name, Type string
}

type Reservation struct {
	ID, ResourceID int64
	Customer       string
	Start, End     time.Time
}

type Store struct{ pool *pgxpool.Pool }

// New не ходит в БД: пул подключается лениво, поэтому сервис стартует и живёт при упавшей БД
// (/healthz=200, /readyz=503) — это нужно для сценария защиты №1.
func New(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = otelpgx.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.pool.Ping(ctx)
}

func (s *Store) ListResources(ctx context.Context) ([]Resource, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, type FROM resources ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Resource, error) {
		var res Resource
		return res, r.Scan(&res.ID, &res.Name, &res.Type)
	})
}

func (s *Store) ResourceType(ctx context.Context, id int64) (string, error) {
	var t string
	err := s.pool.QueryRow(ctx, `SELECT type FROM resources WHERE id = $1`, id).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return t, err
}

// FreeSlots — свободные часовые слоты 09:00–18:00 UTC на дату.
func (s *Store) FreeSlots(ctx context.Context, resourceID int64, day time.Time) ([]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s FROM generate_series($2::timestamptz + interval '9 hour', $2::timestamptz + interval '17 hour', interval '1 hour') s
		WHERE NOT EXISTS (
			SELECT 1 FROM reservations r
			WHERE r.resource_id = $1 AND r.period && tstzrange(s, s + interval '1 hour'))`,
		resourceID, day)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[time.Time])
}

// Create вставляет бронь. Пересечение ловит EXCLUDE-констрейнт в БД (код 23P01) → ErrConflict.
func (s *Store) Create(ctx context.Context, r Reservation) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO reservations (resource_id, customer, period) VALUES ($1, $2, tstzrange($3, $4)) RETURNING id`,
		r.ResourceID, r.Customer, r.Start, r.End).Scan(&id)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "23P01": // exclusion_violation
			return 0, ErrConflict
		case "23503": // foreign_key_violation — ресурс удалили между проверкой и вставкой
			return 0, ErrNotFound
		}
	}
	return id, err
}

func (s *Store) Get(ctx context.Context, id int64) (Reservation, error) {
	r := Reservation{ID: id}
	err := s.pool.QueryRow(ctx,
		`SELECT resource_id, customer, lower(period), upper(period) FROM reservations WHERE id = $1`, id).
		Scan(&r.ResourceID, &r.Customer, &r.Start, &r.End)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// Cancel удаляет бронь и возвращает тип ресурса для метрики.
func (s *Store) Cancel(ctx context.Context, id int64) (string, error) {
	var t string
	err := s.pool.QueryRow(ctx,
		`DELETE FROM reservations r USING resources res WHERE r.id = $1 AND res.id = r.resource_id RETURNING res.type`, id).
		Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return t, err
}
