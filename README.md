# Reservations

Локальный сервис бронирования с PostgreSQL и полным OTel-конвейером: Collector, Prometheus, Tempo, Loki и Grafana.

## Архитектура

```mermaid
flowchart LR
  k6["k6 loadgen"]

  subgraph product["Сервис"]
    app["Reservations API<br/>:8000"]
    pg[("PostgreSQL")]
  end

  subgraph observability["Observability"]
    collector["OTel Collector"]
    tempo["Tempo<br/>трейсы"]
    prometheus["Prometheus<br/>метрики"]
    loki["Loki<br/>логи"]
    grafana["Grafana<br/>дашборды и алерты"]
    sink["alert-sink<br/>уведомления"]
  end

  k6 -->|HTTP| app
  app -->|SQL| pg
  app -->|"OTLP :4317<br/>traces · metrics · logs"| collector
  collector --> tempo
  collector -->|"экспортёр :8889"| prometheus
  collector --> loki
  prometheus -->|scrape :8889| collector
  grafana --> prometheus
  grafana --> tempo
  grafana --> loki
  grafana -->|webhook| sink

  classDef service fill:#e8f0fe,stroke:#4a6fa5,color:#1f2d3d;
  classDef storage fill:#eaf7ea,stroke:#4f8a4f,color:#1f2d1f;
  classDef obsNode fill:#fff4e5,stroke:#c8873a,color:#3d2a14;
  class app,k6 service;
  class pg storage;
  class collector,tempo,prometheus,loki,grafana,sink obsNode;
```

Сервис отправляет телеметрию только по OTLP в Collector; Prometheus забирает метрики с его экспортёра `:8889`, а Grafana объединяет Prometheus, Tempo и Loki, связывая логи, трейсы и метрики по `trace_id`.

## Запуск

Требуются Docker с Compose и Go 1.26. Запуск всей среды:

```sh
docker compose up --build
```

API: `http://localhost:8000`; Grafana: `http://localhost:3000` (анонимный администратор для локальной разработки); Prometheus: `http://localhost:9090`. Логи: `docker compose logs -f app otel-collector`.

Первый запуск собирает образы и может занять несколько минут. Для паузы с сохранением данных БД используйте `docker compose stop`, для продолжения — `docker compose start`.

## Проверки

Запустите `go test ./...`. Для теста конкурентной брони заранее загрузите образ командой `docker pull postgres:16-alpine` или задайте `TEST_DATABASE_URL` тестовой БД со схемой из `db/init.sql`.

```sh
curl -fsS http://localhost:8000/healthz
curl -i http://localhost:8000/readyz
curl -fsS http://localhost:8000/resources
```

## API

| Метод | Путь | Описание | Ответы |
|---|---|---|---|
| `GET` | `/resources` | Список ресурсов | `200` |
| `GET` | `/resources/{id}/availability?date=YYYY-MM-DD` | Свободные часовые слоты на дату | `200`, `404` |
| `POST` | `/reservations` | Создать бронь: `{resource_id, start, end, customer}` | `201`, `404`, `409` (слот занят), `422` |
| `GET` | `/reservations/{id}` | Получить бронь | `200`, `404` |
| `DELETE` | `/reservations/{id}` | Отменить бронь | `204`, `404` |
| `GET` | `/healthz` | Liveness: процесс жив, без обращения к БД | `200` |
| `GET` | `/readyz` | Readiness: `Ping` БД с таймаутом 1 с | `200`, `503` |
| `POST` | `/admin/chaos` | Включить/выключить chaos-задержку | `200`, `400`, `422` |

Примеры:

```sh
# создать бронь
curl -fsS -X POST http://localhost:8000/reservations \
  -H 'Content-Type: application/json' \
  -d '{"resource_id":1,"start":"2027-01-20T10:00:00Z","end":"2027-01-20T11:00:00Z","customer":"alice"}'

# получить бронь / отменить бронь
curl -fsS http://localhost:8000/reservations/{id}
curl -fsS -X DELETE http://localhost:8000/reservations/{id}

# включить chaos (2% запросов, 800–3000 мс) и выключить
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' \
  -d '{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}'
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' -d '{"tail_ratio":0}'
```

Полная схема запросов и ответов — в [openapi.yaml](openapi.yaml).

## Метрики

Приложение отправляет метрики по OTLP в Collector, Collector отдаёт их Prometheus на `:8889`, Prometheus скрейпит раз в 10 с.

| Метрика (в Prometheus) | Тип | Лейблы / смысл |
|---|---|---|
| `http_server_request_duration_seconds_bucket/count/sum` | Histogram | `http_route`, `http_request_method`, `http_response_status_code`, `service_name`; длительность HTTP-запросов, бакеты `0.005…10` с |
| `reservations_created_total` | Counter | `reservations_resource_type`; успешные брони |
| `reservations_conflicts_total` | Counter | `reservations_resource_type`; отказы 409 из-за занятого слота |
| `reservations_cancelled_total` | Counter | `reservations_resource_type`, `reservations_cancel_reason`; отмены |
| `reservations_lead_time_hours_bucket/count/sum` | Histogram | `reservations_resource_type`; время от создания брони до её начала, часы |
| `reservations_ready` | Gauge | `0`/`1`; доступность БД (фоновая проверка + `/readyz`) |
| `httpcheck_status`, `httpcheck_duration_milliseconds` | Gauge | `http_url`, `http_status_class`; проверка `/healthz` силами Collector (`http_check/liveness`) |
| `go_goroutines`, `go_memstats_heap_alloc_bytes`, … | Runtime | Go runtime-метрики для USE-панелей |

Recording rules в Prometheus (`prometheus/rules.yml`): `service:sli_availability:ratio_5m`, `service:sli_latency:ratio_5m`, `route:http_server_request_duration_seconds:p50_5m`, `:p90_5m`, `:p95_5m`, `:p99_5m`, `:p999_5m`. Подробное описание бизнес-метрик — в [SEMCONV.md](SEMCONV.md). Произвольные запросы: <http://localhost:9090/graph>.

## Дашборды Grafana

Grafana провижинится файлами из `grafana/provisioning` и `grafana/dashboards`. По умолчанию доступна на <http://localhost:3000>, при заданном `GRAFANA_PORT` — на этом порту (локально стенд может работать на `:3001`).

- **Reservations — RED + SLO** (`/d/reservations-red`): RPS по маршрутам, доля 5xx и 409 отдельно, P50/P95/P99, бизнес-метрики (брони/конфликты/отмены в минуту), SLI доступности и латентности, остаток error budget, панель логов Loki, пробы сервиса (`reservations_ready` + `httpcheck_status`).
- **Reservations — Long Tail** (`/d/reservations-tail`): P50/P90/P99/P99.9 по маршрутам, heatmap распределения длительности, трафик по маршрутам, готовность БД.
- Папка с дашбордами: **Dashboards → Reservations**.

## Long Tail и алерты

Long Tail включается через `POST /admin/chaos`. Наблюдение:

- дашборд **Reservations — Long Tail** → панель **P50 / P90 / P99 / P99.9 по маршрутам** (при 2% инъекции P50 остаётся ~3 мс, P99 поднимается выше 1 с) и **heatmap**;
- exemplar на панели квантилей → **Query with Tempo** → спан `chaos.tail_delay`;
- лог `chaos tail delay` в Loki с тем же `trace_id` (поле `TraceID` → Tempo);
- алерт **`TailLatencyDegradation`** (`P99 > 1 с` и `P50 < 0.2 с` на маршруте, при выполненном общем latency SLO, `for: 2m`).

Все алерты — Grafana-managed, лежат в `grafana/provisioning/alerting/alerting.yaml`:

| Алерт | Условие | for |
|---|---|---|
| `SLOAvailabilityBreach` | доступность < 99% | 1m |
| `ServiceNotReady` | `reservations_ready < 1` / нет данных | 30s |
| `LatencySLOBreach` | доля запросов быстрее 500 мс < 95% | 2m |
| `TailLatencyDegradation` | P99 > 1 с и P50 < 0.2 с при latency SLI ≥ 95% | 2m |

Где смотреть приходящие уведомления:

- **Grafana → Alerting → Alert rules → папка Reservations** — текущие состояния `Normal` / `Pending` / `Firing`;
- contact point `alert-sink` (webhook) шлёт JSON в контейнер `alert-sink`:
  ```sh
  docker compose logs -f alert-sink
  ```
  В логах видны `[FIRING:...]` и `[RESOLVED]` по каждому алерту; историю можно отфильтровать: `docker compose logs alert-sink | grep '"title"'`;
- **Grafana → Alerting → Alert rules** также показывает переходы после `docker compose stop postgres`, профиля `aggressive` и включения chaos.

## Команды для демонстрации

Если порт `3000` занят, задайте порт Grafana (дальше используется везде):

```sh
export GRAFANA_PORT=3001
```

### Подготовка и baseline

```sh
APP_CPUS=0.1 docker compose up -d --build --wait
PROFILE=baseline docker compose up -d --no-deps --force-recreate loadgen
docker compose logs --tail=20 loadgen
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' -d '{"tail_ratio":0}'
```

Откройте дашборды в папке **Reservations** (`/d/reservations-red`, `/d/reservations-tail`), дождитесь `Normal` у всех правил в Grafana Alerting. Уведомления алертов — в отдельном терминале:

```sh
docker compose logs -f alert-sink
```

Проверка состояний правил:

```sh
curl -fsS "http://localhost:${GRAFANA_PORT:-3000}/api/prometheus/grafana/api/v1/rules"
```

### 1. Отказ PostgreSQL

```sh
docker compose stop postgres
curl -si http://localhost:8000/healthz
curl -si http://localhost:8000/readyz
# ждём Firing у ServiceNotReady и SLOAvailabilityBreach (~1–2 мин)
docker compose start postgres
curl -si http://localhost:8000/readyz
```

### 2. Перегрузка (агрессивный профиль)

```sh
PROFILE=aggressive AGGRESSIVE_RPS=100 AGGRESSIVE_RAMP=10s AGGRESSIVE_HOLD=5m \
  docker compose up -d --no-deps --force-recreate loadgen
docker compose stop -t 5 loadgen
PROFILE=baseline docker compose up -d --no-deps --force-recreate loadgen
```

Ожидается `Firing` у `LatencySLOBreach`; `TailLatencyDegradation` остаётся `Normal`. После возврата к baseline дождитесь `Resolved` и восстановления `service:sli_latency:ratio_5m`.

### 3. Long Tail

```sh
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' \
  -d '{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}'
# ждём Firing у TailLatencyDegradation (~4–5 мин), P50 ~3 мс, P99 > 1 с
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' -d '{"tail_ratio":0}'
# ждём Resolved (~2–3 мин)
```

Проверить цифры в Prometheus:

```sh
curl -sG http://localhost:9090/api/v1/query \
  --data-urlencode 'query=max(route:http_server_request_duration_seconds:p99_5m)'
curl -sG http://localhost:9090/api/v1/query \
  --data-urlencode 'query=max(route:http_server_request_duration_seconds:p50_5m)'
curl -sG http://localhost:9090/api/v1/query \
  --data-urlencode 'query=service:sli_latency:ratio_5m'
```

Трейс с задержкой: exemplar на панели P99 в Long Tail → **Query with Tempo** → спан `chaos.tail_delay`; лог:

```sh
docker compose logs app | grep 'chaos tail delay' | tail
```

API описан в [openapi.yaml](openapi.yaml), метрики — в [SEMCONV.md](SEMCONV.md), исходное задание и сценарии защиты — в [TZ.md](TZ.md).
