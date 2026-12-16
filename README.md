# Reservations

Локальный сервис бронирования с PostgreSQL и полным OTel-конвейером: Collector, Prometheus, Tempo, Loki и Grafana.

## Запуск

Требуются Docker с Compose и Go 1.26. Запуск всей среды:

```sh
docker compose up --build
```

API: `http://localhost:8000`; Grafana: `http://localhost:3000` (анонимный администратор для локальной разработки); Prometheus: `http://localhost:9090`. Логи: `docker compose logs -f app otel-collector`.

Первый запуск собирает образы и может занять несколько минут. Для чистого локального стенда остановить контейнеры можно через `docker compose down`. Не используйте `down -v`, если хотите сохранить данные БД.

## Проверки и демонстрация

Тесты: `go test ./...`. Тест на конкурентный конфликт брони поднимает временный `postgres:16-alpine` через Docker (или берёт DSN из `TEST_DATABASE_URL`).

```sh
curl -fsS http://localhost:8000/healthz
curl -i http://localhost:8000/readyz
curl -fsS http://localhost:8000/resources
```

Loadgen ждёт успешный `/readyz` автоматически. По умолчанию выбран `baseline`; профиль нагрузки можно выбрать при запуске:

```sh
PROFILE=aggressive docker compose up loadgen
```

Включить хвостовые задержки и наблюдать дашборд `Reservations — Long Tail`:

```sh
curl -fsS -X POST http://localhost:8000/admin/chaos \
  -H 'Content-Type: application/json' \
  -d '{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}'
```

Выключить инъекцию: отправить `{"tail_ratio":0,"tail_delay_min_ms":0,"tail_delay_max_ms":0}`. При недоступной БД `/healthz` остаётся успешным, `/readyz` возвращает 503.

API описан в [openapi.yaml](openapi.yaml), метрики — в [SEMCONV.md](SEMCONV.md), исходное задание и сценарии защиты — в [TZ.md](TZ.md).
