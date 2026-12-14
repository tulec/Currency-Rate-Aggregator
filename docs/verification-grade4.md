# Результат полной проверки

12 декабря 2026, Москва. Проверка выполнялась на Docker Desktop с Linux-контейнерами.

## Dockerfile и Compose

Команда выполнена успешно, включая скачивание зависимостей и компиляцию
обоих бинарников внутри Dockerfile:

```powershell
docker compose -f docker-compose.yml -f docker-compose.kafka.yml -f docker-compose.demo.yml up -d --build --scale consumer=2 postgres kafka kafka-init app consumer
```

Запущены `app`, `postgres`, `kafka`, `consumer-1`, `consumer-2`.
`kafka-init` успешно создал/проверил топик и завершился с кодом 0.
API прошёл healthcheck. Проверены образы `rabochaya-app` и `rabochaya-consumer`.

## Сквозная демонстрация

`scripts/Invoke-Grade4Demo.ps1 -SkipBuild` завершился с `PASS` в 15:20 MSK.
Идентификатор прогона: `051ede5a1fec41c4ba6a6b55ba7d0bab`.

Два отдельных consumer в группе `currency-history` получили одну и две
партиции соответственно. Продвижение подтверждённых offset:

| Партиция | До | После | Итоговый lag |
| --- | ---: | ---: | ---: |
| 0 | 3 | 20 | 0 |
| 1 | 3 | 26 | 0 |
| 2 | 3 | 24 | 0 |

Проверены оба источника свежего HTTP-ответа в PostgreSQL history API.
Дополнительно один ID события отправлен 60 раз с разными ключами
партиционирования, чтобы задействовать оба consumer. После обработки всех
сообщений SQL-проверка показала одну запись в `rates` и один маркер в
`processed_rate_events`.

Полные таблицы offset, состав группы, JSON ответов API, повторяемое событие
и итоговые счётчики сохранены в `.tmp/grade4-demo/<run-id>/` и включены
в архив материалов для сдачи.

## Остановка и повторный запуск

`docker compose ... stop -t 15 app consumer` завершился успешно.
По `docker inspect` приложение и **оба** consumer получили код завершения 0.
В логе приложения есть `scheduler stopped` и `server stopped`.

Затем выполнен `up -d --wait --wait-timeout 60 --scale consumer=2 app consumer`.
Окружение оставлено работающим, существующие данные и volumes сохранены.

## Профили для сдачи

Скрипт `Export-Grade4Profiles.ps1` собрал и проверил ZIP с профилями,
соответствующим тестовым бинарником, логами бенчмарков и метаданными среды.
Оба профиля прочитаны `go tool pprof` после извлечения архива.

Повторный замер Go 1.26.1, Windows/386, Intel Core i5-12400F:

| Бенчмарк | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| `BenchmarkRefreshRates` | 4458 | 780 | 13 |
| `BenchmarkTTLCacheGet` | 280.6 | 64 | 1 |

Значения зависят от нагрузки и среды. Это отдельный замер; более ранний
прогон в [grade4.md](grade4.md) сохранён для сопоставления.

Инструкции повторения: [demo-grade4.md](demo-grade4.md) и
[profile-bundle.md](profile-bundle.md).
