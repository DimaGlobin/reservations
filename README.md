# Reservations

Локальный сервис бронирования с PostgreSQL и полным OTel-конвейером: Collector, Prometheus, Tempo, Loki и Grafana.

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

## Репетиция защиты

Поднимите стенд с одинаковым лимитом CPU приложения для всех трёх сценариев. На проверенном стенде при лимите 0,1 ядра baseline работал с 20 запросами/с, а пик в 100 запросов/с нарушал SLO задержки.

```sh
export APP_CPUS=0.1
docker compose up -d --build --wait
docker compose logs --tail=30 loadgen
```

Loadgen начинает работу после `/readyz=200`. В папке **Reservations** откройте RED + SLO и Long Tail. Перед первым сценарием дождитесь данных на обоих дашбордах и состояния `Normal` у четырёх правил в Grafana Alerting. Для контроля уведомлений запустите в отдельном терминале `docker compose logs -f alert-sink`.

| Переменная | Значение по умолчанию | Назначение |
|---|---|---|
| `APP_CPUS` | `0` (без лимита) | Бюджет CPU приложения в ядрах |
| `BASELINE_RPS`, `BASELINE_DURATION` | `20`, `24h` | Интенсивность и продолжительность baseline |
| `AGGRESSIVE_RPS` | `5 × BASELINE_RPS` | Интенсивность на плато aggressive |
| `AGGRESSIVE_RAMP`, `AGGRESSIVE_HOLD` | `30s`, `5m` | Время подъёма и спада, длительность плато |
| `AGGRESSIVE_MAX_VUS` | `1000` | Максимум параллельных VU на aggressive |

### 1. Отказ PostgreSQL

```sh
docker compose stop postgres
curl -si http://localhost:8000/healthz
curl -si http://localhost:8000/readyz
```

Ожидаются `/healthz=200`, `/readyz=503`, рост доли 5xx и `Firing` у `ServiceNotReady` и `SLOAvailabilityBreach`. Разверните в Loki лог `request failed`, нажмите **Tempo** у поля `TraceID` и найдите ошибку подключения в спанах `connect` или `pool.acquire`.

```sh
docker compose start postgres
curl -si http://localhost:8000/readyz
```

Дождитесь `/readyz=200` и уведомлений `Resolved` для обоих алёртов. SLI доступности учитывает ошибки за последние пять минут.

### 2. Перегрузка

```sh
PROFILE=aggressive AGGRESSIVE_RPS=100 AGGRESSIVE_RAMP=10s AGGRESSIVE_HOLD=5m \
  docker compose up -d --no-deps --force-recreate loadgen
```

Цель прогона — рост P50 и P99 при доле запросов до 500 мс ниже 95%. После двух минут нарушения `LatencySLOBreach` перейдёт в `Firing`. `TailLatencyDegradation` останется в `Normal`, поскольку хвостовое правило требует выполненного общего SLO задержки. На машине с другой производительностью подберите `AGGRESSIVE_RPS` по этому критерию. Увеличьте запас VU, если k6 упирается в `AGGRESSIVE_MAX_VUS` и растёт `dropped_iterations`.

В итогах k6 сверяйте `availability_requests`, `create_requests` и `cancel_requests` с 70/20/10. Отмена выполняется после успешного создания в том же VU. При отказах создания доля отмен снижается.

```sh
docker compose stop -t 12 loadgen
docker compose logs --tail=60 loadgen
PROFILE=baseline docker compose up -d --no-deps --force-recreate loadgen
```

Перед включением хвоста дождитесь `Resolved` для `LatencySLOBreach` и восстановления SLI задержки. Проверяйте, что `TailLatencyDegradation` остаётся в `Normal` при возврате к baseline.

### 3. Long Tail

На прогретом baseline включите задержку для 2% запросов.

```sh
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' \
  -d '{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}'
```

На Long Tail P99 за пять минут должен стать выше 1 с при P50 ниже 200 мс. Когда это условие продержится две минуты, ожидается `Firing` только у `TailLatencyDegradation`. На панели квантилей откройте exemplar медленного запроса, нажмите **Query with Tempo** и раскройте `chaos.tail_delay`. Из трейса можно открыть лог `chaos tail delay`, а из HTTP-спана — запрос RPS по маршруту в Prometheus.

```sh
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' -d '{"tail_ratio":0}'
```

Дождитесь `Resolved` для `TailLatencyDegradation`. Повторите три сценария, начиная с нормальных показателей и выключенной инъекции.

API описан в [openapi.yaml](openapi.yaml), метрики — в [SEMCONV.md](SEMCONV.md), исходное задание и сценарии защиты — в [TZ.md](TZ.md).
