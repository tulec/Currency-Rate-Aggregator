# GitHub Actions

Workflow: [`.github/workflows/ci.yml`](../.github/workflows/ci.yml).
Запускается на `push`, `pull_request` и вручную (`workflow_dispatch`).
Новые изменения в той же ветке/PR отменяют предыдущий незавершённый прогон.

## Что проверяется

| Задание | Проверки | Артефакты |
| --- | --- | --- |
| Go checks and coverage | Версия Go из `go.mod`, проверка модулей, `gofmt`, актуальность сгенерированных HTTP-моков, `actionlint`, `go vet`, unit-тесты с coverage | `coverage` |
| Race and Kafka/PostgreSQL integration | PostgreSQL и Kafka через Compose с ожиданием healthcheck; все тесты с `-race` и включёнными интеграционными сценариями, включая два consumer, DLQ и replay | `integration-diagnostics`: вывод тестов, состояние и логи контейнеров |
| Docker build and HTTP smoke test | Полная сборка Dockerfile (server, consumer, replay), запуск образа на mock-источниках, проверка JSON `/health` и `/rates` | `docker-diagnostics`: логи сборки/сервера и ответы API |

Задания работают параллельно, каждое ограничено 15 минутами. Команды с
`tee` выполняются в Bash с `pipefail`, поэтому ошибка теста или сборки не
теряется при сохранении лога. Артефакты хранятся 14 дней и собираются также
при сбое. После интеграции и smoke-теста всегда выполняется очистка только
созданного CI-окружения.

Обычные тесты не обращаются к банкам. Интеграционные тесты включаются через
`RUN_KAFKA_INTEGRATION=1`, создают изолированные топики и данные и очищают
их после проверки. Основное приложение и consumer-сервисы для этого задания
не запускаются: экземпляры consumer создаёт тест. Контейнерный smoke-тест
отдельно использует `RATE_SOURCES=mock`, без PostgreSQL и Kafka.

## Доступ и запуск

Workflow использует `contents: read`, отключает сохранение checkout credentials
и не требует пользовательских secrets. Сторонние Actions закреплены полными
commit SHA с комментариями версий; `actionlint` также имеет фиксированную версию.
Сборка образа локальная для runner: публикации в registry и deployment нет.

После коммита и `push` файла workflow вместе с изменениями приложения результат
будет доступен во вкладке **Actions → CI**. Если репозиторий требует ручного
включения GitHub Actions, включите их в настройках репозитория. Для обязательного
прохождения проверок перед merge настройте branch protection/ruleset отдельно.

Непосредственно в GitHub прогон ещё не выполнялся: файл подготовлен и проверен
локально. Проверка синтаксиса:

```powershell
$env:GOCACHE = Join-Path (Get-Location) '.gocache'
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -color
```

Локально проверены `actionlint`, форматирование, генерация моков без diff,
`go mod verify`, `go vet` и unit-тесты. Покрытие в этом прогоне — 82.6% statements.
Linux-прогон с `-race` и реальными Kafka/PostgreSQL интеграционными тестами
успешен. CI-образ собран, `/health` и `/rates` проверены на mock-источниках;
временный smoke-контейнер удалён. Это проверка команд и конфигурации,
а не результат запуска на GitHub-hosted runner.

Для повтора функциональных команд см. [разработку в README](../README.md)
и [интеграционные проверки](grade5.md). Полный локальный сценарий:
`./scripts/Invoke-Grade5Demo.ps1`. Linux/amd64 нужен для `-race` при установленном
Windows Go/386; соответствующая Docker-команда приведена в [grade4.md](grade4.md).

Исходники закреплённых Actions:
[checkout](https://github.com/actions/checkout/releases/tag/v7.0.1),
[setup-go](https://github.com/actions/setup-go/releases/tag/v7.1.0),
[upload-artifact](https://github.com/actions/upload-artifact/releases/tag/v7.0.2).
