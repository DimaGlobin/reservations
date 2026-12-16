# ТЗ: Observability-конвейер для сервиса бронирования «Reservations»

Защита: **17 декабря 2026**. Команда: 2 человека. Продвинутый трек: **В (Long-Tail задержки)**.

---

## 1. Продукт

**Reservations API** — сервис бронирования ресурсов (переговорки / столики / номера). Бизнес-смысл: пользователь ищет свободный слот, создаёт бронь, отменяет её. Двойное бронирование одного слота запрещено.

### 1.1 Стек (зафиксирован, чтобы не спорить)

| Что | Выбор | Почему |
|---|---|---|
| Язык | Go 1.23+ | |
| HTTP | `net/http` (`ServeMux` с паттернами `GET /reservations/{id}`) + `otelhttp` | Роутер из stdlib, `http.route` берётся из `r.Pattern` |
| OpenAPI | Design-first: `openapi.yaml` → `oapi-codegen` (std-http server) | Спека — источник правды, код сверяется с ней на компиляции |
| БД | PostgreSQL 16 | Даёт сценарий «погасить БД» и DB-спаны по semconv |
| Драйвер БД | `pgx/v5` (`pgxpool`) + `github.com/exaring/otelpgx` | DB-спаны по semconv из коробки |
| Логи | `log/slog` + `go.opentelemetry.io/contrib/bridges/otelslog` | Мост slog → OTel Logs → OTLP |
| Миграции | SQL в `/docker-entrypoint-initdb.d` | Одна схема, мигратор не нужен |
| Генератор нагрузки | k6 | Скриптуемые сценарии, контроль RPS, распределения |
| Инфраструктура | Docker Compose | Одна команда `docker compose up` |

### 1.2 API (OpenAPI 3.0, файл `openapi.yaml` в корне; сервер генерируется `oapi-codegen`)

| Метод | Путь | Описание | Коды |
|---|---|---|---|
| GET | `/resources` | Список ресурсов | 200 |
| GET | `/resources/{id}/availability?date=` | Свободные слоты на дату | 200, 404 |
| POST | `/reservations` | Создать бронь `{resource_id, start, end, customer}` | 201, 409 (слот занят), 422 |
| GET | `/reservations/{id}` | Получить бронь | 200, 404 |
| DELETE | `/reservations/{id}` | Отменить бронь | 204, 404 |
| GET | `/healthz` | Liveness: процесс жив, **без** похода в БД | 200 |
| GET | `/readyz` | Readiness: `SELECT 1` в БД с таймаутом 1 с | 200 / 503 |
| POST | `/admin/chaos` | Включить/выключить инъекцию задержек (трек В) | 200, 400, 422 |

Защита от двойного бронирования — на уровне БД: `EXCLUDE USING gist (resource_id WITH =, period WITH &&)` (нужно `CREATE EXTENSION btree_gist`). Ошибка pgx с кодом `23P01` → 409.

> `oapi-codegen` генерирует OpenAPI 3.0 — поэтому спека 3.0, не 3.1.

---

## 2. Архитектура

```
 k6 (ждёт /readyz=200) ──HTTP──▶ reservations-api ──SQL──▶ postgres
                                    │ OTel SDK (traces, metrics, logs)
                                    ▼ OTLP gRPC :4317
                              otel-collector
                     ┌──────────────┼───────────────┐
                     ▼              ▼               ▼
                   Tempo     Prometheus (scrape   Loki (OTLP
                 (OTLP)      collector :8889)      /otlp)
                     └──────────────┼───────────────┘
                                    ▼
                                 Grafana (datasources + dashboards + alerting)
```

**Правила:**
- Сервис шлёт **всё** только по OTLP в Collector. Никаких прямых экспортёров в Prometheus/Loki/Tempo из приложения.
- Collector: `receivers: otlp` → `processors: memory_limiter, batch` → `exporters: otlp/tempo, prometheus, otlphttp/loki`. Receiver `http_check/liveness` проверяет `/healthz` и отправляет результат в Prometheus.
- Grafana провижинится файлами (`grafana/provisioning/...`): datasources, dashboards, alert rules. Никаких ручных кликов — всё воспроизводится с нуля.

### 2.1 Контракт между участниками (фиксируем в день 1, дальше работаем параллельно)

| Параметр | Значение |
|---|---|
| `service.name` | `reservations-api` |
| `service.version` | из env `SERVICE_VERSION`, дефолт `0.1.0` |
| `deployment.environment.name` | `local` |
| OTLP endpoint | `OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4317` |
| Порт API | `8000` |
| HTTP-метрика длительности | `http.server.request.duration` (s) → в Prometheus `http_server_request_duration_seconds_bucket` |
| Бакеты гистограммы (`sdkmetric.NewView` + `AggregationExplicitBucketHistogram`) | `0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 5, 10` |
| Лейблы HTTP-метрики | `http_request_method`, `http_route`, `http_response_status_code`, `service_name` |
| Бизнес-метрики | см. §3.2, имена из `SEMCONV.md` |
| Лог-формат | JSON, поля: `timestamp, severity, body, trace_id, span_id, service.name, + атрибуты` |

> Бакеты важны для трека В: `histogram_quantile` интерполирует внутри бакета, без мелких бакетов в зоне 0.5–3 с P99 будет «прыгать» на границах.

---

## 3. Инженерные требования

### 3.1 Semantic Conventions (официальные)
- HTTP: `http.request.method`, `http.route`, `http.response.status_code`, `url.path`, `server.address` — через `otelhttp`. **Проверить**, что `http.route` = шаблон (`/reservations/{id}`), а не сырой путь — иначе взрыв кардинальности в Prometheus.
- БД: `db.system`, `db.namespace`, `db.operation.name`, `db.query.text` — через `otelpgx`.
- Ресурс: `service.name`, `service.version`, `deployment.environment.name` через `resource.New(..., resource.WithAttributes(semconv.ServiceName(...)))` — константы брать из пакета `go.opentelemetry.io/otel/semconv/vX.Y.Z`, строки руками не писать.
- Runtime-метрики Go (горутины, GC, heap) — `go.opentelemetry.io/contrib/instrumentation/runtime`, для USE-панелей.
- Перед защитой — проверка: открыть любой трейс в Tempo и сверить атрибуты со спецификацией.

### 3.2 Собственные semconv (`SEMCONV.md`)
Неймспейс `reservations.*`. Минимальный набор:

| Метрика | Тип | Ед. | Атрибуты | Смысл |
|---|---|---|---|---|
| `reservations.created` | Counter | `{reservation}` | `reservations.resource.type` | Успешные брони |
| `reservations.conflicts` | Counter | `{conflict}` | `reservations.resource.type` | Попытки забронировать занятый слот (409) |
| `reservations.cancelled` | Counter | `{reservation}` | `reservations.resource.type`, `reservations.cancel.reason` | Отмены |
| `reservations.lead_time` | Histogram | `h` | `reservations.resource.type` | За сколько часов до начала бронируют |

Для каждой: имя, тип, единица (UCUM), атрибуты с допустимыми значениями, кардинальность (запрещено класть `customer`, `reservation.id` в лейблы), пример PromQL.

### 3.3 Пробы
- `/healthz` — только «процесс жив». Не трогает БД (иначе при падении БД оркестратор перезапустит здоровый процесс).
- `/readyz` — проверяет БД. Падение БД → 503 → видно на дашборде.
- Пробы исключены из трейсинга (`otelhttp.WithFilter`), чтобы не засорять Tempo.
- Graceful shutdown: по SIGTERM — `srv.Shutdown(ctx)`, затем `tracerProvider/meterProvider/loggerProvider.Shutdown(ctx)`, иначе последние батчи телеметрии теряются.

### 3.4 Триггер нагрузки (CI/CD-паттерн)
Контейнер `loadgen`: entrypoint-скрипт поллит `GET /readyz` каждые 2 с, таймаут 120 с; только после `200` запускает `k6 run`. Не дождался → exit 1 (имитация упавшего пайплайна). Логирует каждую попытку.

### 3.5 Корреляция
- Логи: `slog` с хендлером `otelslog` → OTLP → Collector → Loki. `trace_id`/`span_id` берутся из `context.Context`, поэтому **только** `slog.InfoContext(ctx, ...)` / `ErrorContext` — вызов без ctx даёт лог без trace_id. Дубль в stdout через `slog.NewJSONHandler` (fan-out двух хендлеров).
- Grafana: в datasource Loki — derived field `trace_id` → Tempo; в Tempo — `tracesToLogs` → Loki; `tracesToMetrics` → Prometheus. Результат: из лога в трейс и обратно в один клик.
- Бонус: exemplars на гистограмме → клик по точке P99 открывает конкретный медленный трейс.

---

## 4. Дашборды, SLI/SLO, алёрты

### 4.1 Дашборд «Reservations — RED»
- Rate: RPS по `http_route`.
- Errors: доля 5xx, отдельно 409 (бизнес-ошибка, не SLO).
- Duration: P50 / P95 / P99 по роуту.
- Бизнес: брони/мин, конфликты/мин, отмены/мин.
- Состояние: `/readyz` (из метрики или probe), инстанс жив.
- Панель логов (Loki) с ошибками + ссылки на трейсы.

### 4.2 SLI / SLO
| SLO | SLI (PromQL-идея) | Цель | Окно |
|---|---|---|---|
| Доступность | `1 - rate(5xx) / rate(all)` | 99% | 5 мин |
| Латентность | доля запросов `le="0.5"` / все | 95% < 500 мс | 5 мин |

На дашборде: текущее значение SLI, линия SLO, остаток error budget.

### 4.3 Алёрты (Grafana-managed, провижен файлами)
| Алёрт | Условие | for |
|---|---|---|
| `SLOAvailabilityBreach` | доступность < 99% | 1m |
| `ServiceNotReady` | readyz != 200 / нет успешных запросов к БД | 30s |
| `LatencySLOBreach` | доля быстрых < 95% | 2m |
| `TailLatencyDegradation` (трек В) | см. §5 | 2m |

Contact point: любой рабочий (webhook на локальный `webhook.site`/контейнер-эхо, Telegram) — на защите алёрт должен **визуально сработать**.

---

## 5. Продвинутый трек В — Long-Tail задержки

### 5.1 Источник хвоста (в сервисе)
`POST /admin/chaos {"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}` добавляет задержку указанной доле запросов. При положительном минимуме распределение **лог-нормальное** с обрезкой по границам, при нуле используется равномерное. Конфиг хранится в `atomic.Pointer[ChaosConfig]`. Middleware учитывает `ctx.Done()` и записывает задержку отдельным спаном `chaos.tail_delay`.

`tail_ratio` задаётся от 0 до 1. Границы в миллисекундах задаются парой, `0 <= min <= max <= 9223372036854`. Некорректная конфигурация возвращает `422`, ошибка декодирования тела возвращает `400`. Для выключения можно опустить обе границы и передать только `{"tail_ratio":0}`.

### 5.2 Агрессивный генератор (k6)
- Executor `ramping-arrival-rate` (open model: RPS не падает, когда сервис тормозит — иначе хвост маскируется, coordinated omission).
- Микс сценариев: 70% availability, 20% create, 10% cancel; ~10% create в «горячие» слоты → честные 409.
- Профили `baseline` и `aggressive` переключаются через `PROFILE`. По умолчанию пик в пять раз выше baseline. Интенсивность и время плато можно задать через `AGGRESSIVE_RPS` и `AGGRESSIVE_HOLD`.

### 5.3 Квантили и алёрт
```promql
# P99
histogram_quantile(0.99, sum by (le, http_route) (rate(http_server_request_duration_seconds_bucket[5m])))
# P50
histogram_quantile(0.50, sum by (le, http_route) (rate(http_server_request_duration_seconds_bucket[5m])))
```
`TailLatencyDegradation` срабатывает при **P99 > 1 с и P50 < 0,2 с** на маршруте, пока общий SLO задержки выполнен. Нарушение общего SLO обнаруживает `LatencySLOBreach`, даже если медиана части маршрутов ещё в норме. На дашборде показаны P50/P90/P99/P99.9 и heatmap гистограммы.

Вынести P99/P50 в Prometheus recording rules (`job:http_p99:5m`), алёрт строить по ним.

---

## 6. Сценарий защиты (репетируем минимум 2 раза)

| # | Ломаем | Что должно сработать | Как локализуем |
|---|---|---|---|
| 1 | `docker compose stop postgres` | `ServiceNotReady`, `SLOAvailabilityBreach` | Дашборд: 5xx↑ → трейс: DB-спан с ошибкой → лог с тем же `trace_id`: connection refused |
| 2 | Паразитная нагрузка: `loadgen` в профиле `aggressive` | `LatencySLOBreach` | P50 и P99 растут вместе, RPS ×5 → перегрузка, не баг |
| 3 | `POST /admin/chaos tail_ratio=0.02` | **только** `TailLatencyDegradation` | P50 ровный, P99 вверх → exemplar → трейс со спаном `chaos.tail_delay` |

Восстановление: `docker compose start postgres`, `tail_ratio=0` → алёрты в Resolved.

---

## 7. Структура репозитория

```
reservations/
├── cmd/reservations/main.go  # сервис: wiring, OTel setup, shutdown (Участник A)
├── internal/                 # api (сгенерированное + хендлеры), store (pgx), telemetry, chaos — A
├── db/init.sql               # схема + сиды ресурсов — A
├── go.mod, Dockerfile        # A (multi-stage → distroless)
├── openapi.yaml              # A
├── SEMCONV.md                # A
├── loadgen/                  # k6 скрипты + wait-for-ready.sh (Участник B)
├── otel-collector/config.yaml        # B
├── prometheus/prometheus.yml, rules.yml   # B
├── tempo/, loki/             # B
├── grafana/provisioning/{datasources,dashboards,alerting}/   # B
├── docker-compose.yml        # B (сервис app описывает A)
└── README.md                 # запуск + runbook защиты (оба)
```

---

## 8. Разделение работ

### Участник A — «Продукт и инструментирование»
1. `openapi.yaml` **первым делом** (design-first) → `oapi-codegen` → хендлеры.
2. Go-сервис: `db/init.sql`, `pgxpool`, эндпоинты из §1.2, защита от двойной брони (`23P01` → 409).
3. `/healthz`, `/readyz` с правильной семантикой, graceful shutdown.
4. OTel SDK: `TracerProvider`, `MeterProvider` (+ View с бакетами), `LoggerProvider` — всё через OTLP gRPC; `otelhttp`, `otelpgx`, runtime-метрики.
5. `slog` → `otelslog` + JSON в stdout, логи только через `*Context`-методы, осмысленные логи на бизнес-событиях и ошибках.
6. Бизнес-метрики + `SEMCONV.md`.
7. Трек В (сервисная часть): `/admin/chaos`, лог-нормальная инъекция, спан `chaos.tail_delay`.
8. `Dockerfile` сервиса (multi-stage, `CGO_ENABLED=0`, distroless). В distroless нет `curl` — healthcheck в compose делает B через отдельный флаг бинаря (`/app -healthcheck`) или проверку с `loadgen`.
9. Тест на конфликт брони (`go test` с двумя параллельными POST на один слот → ровно один 201).

### Участник B — «Платформа observability и нагрузка»
1. `docker-compose.yml`: postgres, app, collector, tempo, prometheus, loki, grafana, loadgen; healthchecks.
2. Конфиг Collector (otlp → tempo / prometheus / loki), `memory_limiter`, `batch`.
3. Tempo, Loki, Prometheus конфиги; Prometheus скрейпит Collector, включены exemplars.
4. Grafana provisioning: datasources с корреляцией (logs↔traces↔metrics).
5. Дашборд RED + SLO + бизнес-панели; дашборд трека В (квантили, heatmap).
6. Recording rules + алёрты из §4.3 и §5.3, contact point.
7. `loadgen`: `wait-for-ready.sh` + k6 сценарии `baseline`/`aggressive`.
8. Runbook защиты в README (команды для каждого сценария §6).

### Совместно
- День 1: согласовать контракт §2.1 (30 мин) — после этого A и B не блокируют друг друга.
- Пока у A нет сервиса, B проверяет пайплайн на `telemetrygen` (утилита из otel-collector-contrib) или простом стабе.
- Кросс-ревью: A проверяет дашборды и алёрты, B проверяет semconv и SEMCONV.md.
- Репетиции защиты.

---

## 9. План по датам

| Даты | A | B |
|---|---|---|
| 01–02.12 | Контракт §2.1, `openapi.yaml`, скелет Go + Postgres | Контракт §2.1, compose со всеми бэкендами, collector |
| 03–06.12 | Эндпоинты, OTel traces/metrics/logs, пробы | Datasources + корреляция, loadgen с wait-for-ready, проверка на telemetrygen |
| 07–09.12 | Бизнес-метрики, SEMCONV.md, openapi.yaml | Дашборд RED, SLI/SLO, базовые алёрты |
| 10–12.12 | Трек В: chaos-middleware + `/admin/chaos` | Трек В: k6 aggressive, recording rules, Tail-алёрт, дашборд квантилей |
| 13–14.12 | **Интеграция**: всё вместе, фиксы | **Интеграция**: всё вместе, фиксы |
| 15–16.12 | Репетиции сценариев §6, README/runbook | Репетиции, тюнинг порогов алёртов |
| 17.12 | Защита | Защита |

---

## 10. Критерии готовности (Definition of Done)
- [ ] `git clone && docker compose up -d` поднимает всё без ручных шагов; через ~2 мин в Grafana есть данные.
- [ ] Loadgen стартует только после `/readyz=200` (видно в его логах).
- [ ] Любой трейс в Tempo содержит HTTP- и DB-спаны с атрибутами по semconv.
- [ ] Из лога в Loki → трейс в Tempo в один клик, и обратно.
- [ ] `SEMCONV.md` описывает все бизнес-метрики; `openapi.yaml` покрывает все эндпоинты.
- [ ] Дашборды показывают RED, SLI/SLO, бизнес-метрики, квантили P50/P99.
- [ ] Все 3 сценария §6 воспроизводятся, нужные алёрты переходят в Firing, а `TailLatencyDegradation` **не** срабатывает в сценарии 2.
