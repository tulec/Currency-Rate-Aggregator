# Второй семестр: требования на «4»

Источник: [таблица требований](https://docs.google.com/spreadsheets/d/1rQTs3bYIReT0Z65XdE2tz1H1xODEW36MXXjYuZ6984k/edit).
Столбец «На 4» включает все требования «На 3». Требования только на «5»
(circuit breaker, DLQ, эксперимент с GOMAXPROCS и backpressure) описаны
в [расширении на «5»](grade5.md).

Для сдачи доступны [сценарий демонстрации](demo-grade4.md) и
[упаковка профилей в ZIP](profile-bundle.md).
Полная сборка Dockerfile, два отдельных процесса consumer, повторы события
и остановка проверены: [результаты](verification-grade4.md).

## Соответствие реализации

| Критерий | Реализация | Проверка |
| --- | --- | --- |
| Дженерики | `cache.Cache[T]`, типизированные значения без приведения к `any`; `TTLCache` — специализация для `domain.RateResult` | Тесты строк, чисел и структуры со срезом, срока действия и конкурентного доступа в `internal/cache` |
| Два паттерна | Functional options: `service.WithMaxConcurrentFetches`; fluent API: `.WithMetrics(...).WithLogger(...)` | Конструкторы агрегатора принимают опции; настройки применены в `cmd/server` |
| Конкурентность | Параллельный опрос источников; общий для всех запросов агрегатора семафор | Тесты предельного числа вызовов, отмены ожидания и повторного использования слота |
| Контекст и остановка | Контекст у HTTP, источников, повторов, Kafka и SQL; тайм-аут каждой попытки | SIGTERM/Interrupt останавливает scheduler; HTTP прекращает приём, завершает активные запросы в пределах `SHUTDOWN_TIMEOUT`, затем отменяет оставшиеся |
| Повторы | Ограниченные попытки; `min(BaseDelay * 2^retry, MaxDelay)` с full jitter; временные HTTP 408/429/5xx и транспортные сбои | `retry_client_test.go`: постоянные ошибки, тайм-ауты, отмена, исчерпание попыток, cap и jitter; окончательная ошибка попадает в метрики/лог агрегатора |
| Kafka | Producer отправляет набор свежих курсов; consumer group пишет историю | `FetchMessage` → проверка события → транзакция PostgreSQL → синхронный `CommitMessages`; две копии consumer в одной группе |
| Идемпотентность | ID события + уникальная запись обработки и курсы в одной транзакции | Повторные, конкурентные доставки и откат при ошибке; после сбоя между SQL commit и Kafka commit событие безопасно обрабатывается повторно |
| Синхронизация | `RWMutex` кеша, каналы и семафор агрегатора; уникальное ограничение PostgreSQL между процессами | `go test -race ./...`, интеграционный тест конкурентных дублей |
| Бенчмарки | Собственный TTL-кеш, а также агрегация `RefreshRates` | `ns/op`, `B/op`, `allocs/op`; подготовка fixtures до `ResetTimer` |
| Профилирование | CPU и memory под параллельной воспроизводимой нагрузкой без интернета | Команды и результаты ниже |

## Запуск Kafka и двух consumer

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml up -d --build --scale consumer=2 postgres kafka kafka-init app consumer
docker compose -f docker-compose.yml -f docker-compose.kafka.yml logs -f consumer
```

Топик `currency-rates` создаётся с тремя партициями. Все consumer используют
`KAFKA_GROUP_ID=currency-history`; Kafka распределяет партиции между ними.
Producer работает синхронно с `RequireAll`. В одноброкерном окружении это
подтверждение одного брокера; репликация для production требует нескольких брокеров.

Пример отдельных локальных процессов (каждый блок — отдельный терминал):

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml up -d postgres kafka kafka-init
$env:DATABASE_URL = 'postgres://currency:currency@localhost:5433/currency_rates?sslmode=disable'
$env:KAFKA_BROKERS = 'localhost:9092'
$env:RATE_SOURCES = 'mock'
go run ./cmd/server
```

```powershell
$env:DATABASE_URL = 'postgres://currency:currency@localhost:5433/currency_rates?sslmode=disable'
$env:KAFKA_BROKERS = 'localhost:9092'
$env:KAFKA_GROUP_ID = 'currency-history'
go run ./cmd/consumer
```

Повторите второй блок ещё в одном терминале. Переменные из `.env.example`
для `go run` нужно экспортировать: Go сам не загружает `.env`.

При `KAFKA_BROKERS` история обновляется асинхронно. Успешный свежий ответ
`/rates` означает подтверждённую публикацию, а не немедленную запись в PostgreSQL.
Кеширование сохраняет прежнюю семантику: cache hit не публикует событие,
`RefreshRates` всегда получает и публикует свежие данные.

Consumer обрабатывает сообщения последовательно в своём процессе, поэтому
не фиксирует высокий offset поверх несохранённого сообщения. В текущей
версии CLI включает DLQ: ошибка обработки сначала надёжно сохраняется туда,
затем подтверждается исходный offset. Если DLQ или фиксация offset недоступны,
consumer завершается с ошибкой и Compose перезапускает его. В библиотечном
`NewConsumer` без DLQ-опции сохранена политика остановки при первой ошибке.

Идемпотентность относится к повторной доставке **того же ID события**:
новый успешный refresh — новое наблюдение и новое событие. Подтверждение
producer может потеряться после фактической записи брокером; повтор
внешнего HTTP-запроса создаёт новое событие. Между разными refresh нет
гарантии exactly-once. Механизм outbox в этой версии не используется.

## Тесты и статический анализ

```powershell
$env:GOCACHE = Join-Path (Get-Location) '.gocache'
go test ./...
go vet ./...
go test -race ./...
```

Для race detector нужен поддерживаемый 64-битный Go и C-компилятор.
На Windows с Go `windows/386` можно проверить код в Linux-контейнере:

```powershell
docker run --rm --mount "type=bind,source=$((Get-Location).Path),target=/src" -w /src -e GOCACHE=/src/.gocache-linux golang:1.26 go test -race ./...
```

Обычные тесты используют локальные fixtures и моки, не Kafka в интернете.
Интеграционные тесты запускаются отдельно с локальными Kafka/PostgreSQL
и изолируют свои данные и топики.

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml up -d postgres kafka kafka-init
$env:RUN_KAFKA_INTEGRATION = '1'
$env:KAFKA_BROKERS = 'localhost:9092'
$env:TEST_DATABASE_URL = 'postgres://currency:currency@localhost:5433/currency_rates?sslmode=disable'
go test ./internal/events -run '^TestKafkaPostgresEventIntegration$' -count=1 -v -timeout 2m
Remove-Item Env:RUN_KAFKA_INTEGRATION
```

Тест создаёт отдельный топик с двумя партициями, запускает два consumer
в одной группе, проверяет событие от producer и пакет из 60 событий,
детерминированно распределённых между обеими партициями. Проверяется
участие обоих consumer и запись всех событий. Затем 16 конкурентных доставок одного ID должны
создать одну запись истории; ошибка во второй записи события должна
откатить первую запись вместе с маркером обработки. Тест удаляет только
свои данные и свой топик.

Проверено 12 декабря 2026:

- `go test ./...` и `go vet ./...` — успешно;
- интеграционный тест Kafka/PostgreSQL — успешно;
- `go test -race ./... -count=1 -timeout 2m` в Linux-контейнере, с включённым
  `RUN_KAFKA_INTEGRATION=1` — успешно, гонки не обнаружены;
- сквозной HTTP → Kafka → PostgreSQL smoke-тест: курсы появились в API истории;
- SIGTERM сервера и отдельного consumer: оба завершились с кодом 0, scheduler
  остановился, сервер записал `server stopped`.

Временные smoke-контейнеры удалены. После полной Compose-проверки оставлены
запущенными API, Kafka, PostgreSQL и два consumer в демонстрационном
режиме с mock-источниками; данные и volumes сохранены.

## Бенчмарки и профили

```powershell
$env:GOCACHE = Join-Path (Get-Location) '.gocache'
go test ./internal/cache -run '^$' -bench '^BenchmarkTTLCacheGet$' -benchmem -benchtime 1s
New-Item -ItemType Directory -Force profiles | Out-Null
go test ./internal/service -run '^$' -bench '^BenchmarkRefreshRates$' -benchmem -benchtime 3s -cpuprofile profiles/cpu.pprof -memprofile profiles/memory.pprof
go tool pprof -top profiles/cpu.pprof
go tool pprof -top -alloc_space profiles/memory.pprof
go tool pprof -http localhost:8081 profiles/cpu.pprof
```

Замер 12 декабря 2026, Go 1.26.1 `windows/386`, Intel Core i5-12400F,
12 логических CPU. Это результат конкретной машины, не норматив:

| Бенчмарк | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| `BenchmarkTTLCacheGet` | 214.0 | 64 | 1 |
| `BenchmarkRefreshRates` | 4115 | 780 | 13 |

`BenchmarkRefreshRates` использует две исправные mock-банка и один
недоступный источник; конкурентные вызовы обходят кеш, настройки fixtures
не входят в измерение. Сетевые задержки в этом замере отсутствуют.
Memory-профиль с `alloc_space` показывает все выделения за прогон, а не
объём удерживаемой памяти: 81.76% выделений пришлись непосредственно на
`Aggregator.fetchFreshRates` (канал результатов, срезы, замыкания), 6.74%
на `errgroup.Go`. В CPU-профиле преобладает синхронизация/планирование
(`runtime.semasleep` — 44.49% выборок). Эти наблюдения относятся к
искусственной нагрузке быстрых mock-источников, а не доказывают узкое
место реальных банковских HTTP-запросов.

Профили сохраняются локально в `profiles/`; `*.pprof` и тестовые бинарники
исключены из Git как результаты выполнения. Они воспроизводятся указанной
командой.
